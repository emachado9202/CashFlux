// SPDX-License-Identifier: MIT

package sharedws

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// Bundle labels domain-separate the plaintext of an account private bundle.
// Version 1 holds the private keys only; version 2 adds the account's pinned
// keys (see AccountPins). Both open; only version 2 is written.
const (
	bundleLabelV1 = "cfshare/account-bundle/v1"
	bundleLabelV2 = "cfshare/account-bundle/v2"
)

// Identity names the account a device is signed in as on one server.
// ServerID must be the server's stable identity, byte-identical on every
// device, never a URL fallback.
type Identity struct {
	ServerID string `json:"serverId"`
	UserID   string `json:"userId"`
}

func (id Identity) valid() bool {
	return strings.TrimSpace(id.ServerID) != "" && strings.TrimSpace(id.UserID) != ""
}

// Account is an account's private keys and pinned keys together with the
// server version of the published row, needed for compare-and-swap updates.
type Account struct {
	Keys    *sharing.AccountKeys
	Pins    AccountPins
	Version int64
}

// CachedAccount is this device's own copy of the account (kept encrypted at
// rest by the caller). Owner names the account it belongs to; a copy with
// another owner is never published as this account's keys.
type CachedAccount struct {
	Owner   Identity
	Private []byte
	Pins    AccountPins
}

func (c CachedAccount) belongsTo(id Identity) bool {
	return len(c.Private) > 0 && c.Owner == id
}

// BindBundle prefixes the private key bytes and pinned keys with the bundle
// label, server ID and user ID, so the sealed bundle only opens as this
// account's.
func BindBundle(id Identity, private []byte, pins AccountPins) ([]byte, error) {
	raw, err := pins.encode()
	if err != nil {
		return nil, err
	}
	return joinLP([]byte(bundleLabelV2), []byte(id.ServerID), []byte(id.UserID), private, raw), nil
}

// UnbindBundle checks the label, server ID and user ID bound by BindBundle
// and returns the private key bytes and pinned keys. A version 1 bundle has
// no pins. A mismatch matches ErrBundleMismatch.
func UnbindBundle(id Identity, plain []byte) ([]byte, AccountPins, error) {
	parts, err := splitLP(plain, 5)
	if err != nil {
		if parts, err = splitLP(plain, 4); err != nil {
			return nil, AccountPins{}, fmt.Errorf("%w: %v", ErrBundleMismatch, err)
		}
		if string(parts[0]) != bundleLabelV1 {
			return nil, AccountPins{}, fmt.Errorf("%w: unknown bundle format", ErrBundleMismatch)
		}
	} else if string(parts[0]) != bundleLabelV2 {
		return nil, AccountPins{}, fmt.Errorf("%w: unknown bundle format", ErrBundleMismatch)
	}
	if string(parts[1]) != id.ServerID || string(parts[2]) != id.UserID {
		return nil, AccountPins{}, fmt.Errorf("%w: bundle is bound to another server or account", ErrBundleMismatch)
	}
	var pins AccountPins
	if len(parts) == 5 {
		if pins, err = decodePins(parts[4]); err != nil {
			return nil, AccountPins{}, fmt.Errorf("%w: %v", ErrBundleMismatch, err)
		}
	}
	return parts[3], pins, nil
}

// SealAccountBundle binds and seals keys and pins for upload.
func SealAccountBundle(id Identity, keys *sharing.AccountKeys, pins AccountPins, box Sealer) ([]byte, error) {
	if box == nil {
		return nil, ErrNoPasscode
	}
	private := keys.MarshalPrivate()
	defer clear(private)
	bound, err := BindBundle(id, private, pins)
	if err != nil {
		return nil, err
	}
	defer clear(bound)
	sealed, err := box.Seal(bound)
	if err != nil {
		return nil, fmt.Errorf("sharedws: seal account bundle: %w", err)
	}
	return sealed, nil
}

// openAccountBundle opens, unbinds and parses a sealed bundle and checks it
// against the published public keys.
func openAccountBundle(id Identity, sealed []byte, box Sealer, published sharing.PublicKeys) (*sharing.AccountKeys, AccountPins, error) {
	if box == nil {
		return nil, AccountPins{}, ErrNoPasscode
	}
	plain, err := box.Open(sealed)
	if err != nil {
		return nil, AccountPins{}, fmt.Errorf("%w: %v", ErrBundleUnreadable, err)
	}
	defer clear(plain)
	private, pins, err := UnbindBundle(id, plain)
	if err != nil {
		return nil, AccountPins{}, err
	}
	keys, err := keysMatching(private, published)
	if err != nil {
		return nil, AccountPins{}, err
	}
	return keys, pins, nil
}

// keysMatching parses private key bytes and checks them against published.
func keysMatching(private []byte, published sharing.PublicKeys) (*sharing.AccountKeys, error) {
	keys, err := sharing.UnmarshalAccountKeys(private)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBundleMismatch, err)
	}
	if !samePublic(keys.Public(), published) {
		keys.Destroy()
		return nil, fmt.Errorf("%w: private keys do not match the published public keys", ErrBundleMismatch)
	}
	return keys, nil
}

func samePublic(a, b sharing.PublicKeys) bool {
	return bytes.Equal(a.SignPublic, b.SignPublic) && bytes.Equal(a.KEMPublic, b.KEMPublic)
}

// LoadOrCreateAccount returns the account's keys and pins, creating and
// publishing them the first time. cache is this device's own copy of the
// account; it lets a device whose passcode no longer opens the server bundle
// (for example after a passcode change that crashed before re-sealing)
// recover, and lets a device whose server lost the row publish the same keys
// again. box may be nil when the passcode is unknown; then only the local
// copy can be used and nothing is published.
//
// The lifecycle is:
//   - Found and opens with box: use it, adding pins only the local copy holds
//     (pins recorded before they were kept in the bundle) and publishing them.
//   - Found, does not open, local copy matches the public keys: use the local
//     copy and re-seal the bundle under box when box is available.
//   - Found, does not open, no usable local copy: ErrBundleUnreadable. Keys
//     are never regenerated over an existing row.
//   - Not found, local copy of this account: publish the local copy again, so
//     wraps already sealed to these keys still open.
//   - Not found, no local copy: generate, seal and publish with compare-and-
//     swap; if another device won the race, adopt the server's row instead.
func LoadOrCreateAccount(ctx context.Context, rpc RPC, id Identity, box Sealer, cache CachedAccount) (*Account, error) {
	if !id.valid() {
		return nil, ErrInvalidBinding
	}
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := rpc.GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{})
		if err != nil {
			return nil, fmt.Errorf("sharedws: load account keys: %w", err)
		}
		if resp.Found {
			return adoptPublished(ctx, rpc, id, box, cache, resp)
		}
		if box == nil {
			return nil, ErrNoPasscode
		}
		var keys *sharing.AccountKeys
		pins := AccountPins{}
		if cache.belongsTo(id) {
			// The server lost this account's row. Generating new keys here
			// would strand every wrap sealed to the old ones.
			if keys, err = sharing.UnmarshalAccountKeys(cache.Private); err != nil {
				return nil, fmt.Errorf("%w: this device's copy of the account keys is unreadable: %v", ErrBundleMismatch, err)
			}
			pins = cache.Pins.Clone()
		} else if keys, err = sharing.GenerateAccountKeys(); err != nil {
			return nil, fmt.Errorf("sharedws: generate account keys: %w", err)
		}
		sealed, err := SealAccountBundle(id, keys, pins, box)
		if err != nil {
			keys.Destroy()
			return nil, err
		}
		pub := keys.Public()
		put, err := rpc.PutAccountKeys(ctx, backendrpc.PutAccountKeysRequest{
			SignPublic: pub.SignPublic, KEMPublic: pub.KEMPublic, PrivateBundle: sealed, ExpectedVersion: 0,
		})
		if err != nil {
			keys.Destroy()
			return nil, fmt.Errorf("sharedws: publish account keys: %w", err)
		}
		if put.Updated {
			return &Account{Keys: keys, Pins: pins, Version: put.Version}, nil
		}
		// Another device published first; adopt its keys on the next pass.
		keys.Destroy()
	}
	return nil, errors.New("sharedws: account keys changed while publishing; try again")
}

func adoptPublished(ctx context.Context, rpc RPC, id Identity, box Sealer, cache CachedAccount, resp backendrpc.GetAccountKeysResponse) (*Account, error) {
	published := sharing.PublicKeys{SignPublic: resp.SignPublic, KEMPublic: resp.KEMPublic}
	if box != nil {
		keys, pins, err := openAccountBundle(id, resp.PrivateBundle, box, published)
		if err == nil {
			account := &Account{Keys: keys, Pins: pins, Version: resp.Version}
			if probe := account.Pins.Clone(); len(cache.Private) > 0 && cache.Owner == id && probe.Merge(cache.Pins) {
				// Pins this device recorded before they were kept in the
				// bundle: publish them so the account's other devices see them.
				if err := UpdateAccountPins(ctx, rpc, id, account, box, func(p *AccountPins) bool { return p.Merge(cache.Pins) }); err != nil {
					return account, fmt.Errorf("sharedws: account keys loaded but this device's pins were not published: %w", err)
				}
			}
			return account, nil
		}
		if errors.Is(err, ErrBundleMismatch) || len(cache.Private) == 0 {
			return nil, err
		}
	}
	if len(cache.Private) == 0 {
		if box == nil {
			return nil, ErrNoPasscode
		}
		return nil, ErrBundleUnreadable
	}
	keys, err := keysMatching(cache.Private, published)
	if err != nil {
		return nil, err
	}
	account := &Account{Keys: keys, Pins: cache.Pins.Clone(), Version: resp.Version}
	if box != nil {
		// The local copy is authoritative for this account's keys and the
		// server bundle is sealed under an older passcode: re-seal it now.
		if err := ResealAccount(ctx, rpc, id, account, box); err != nil {
			return account, fmt.Errorf("sharedws: account keys loaded but could not be re-sealed: %w", err)
		}
	}
	return account, nil
}

// ResealAccount re-encrypts the account bundle, pins included, under box
// (the new passcode) with compare-and-swap. On a lost race it reloads the
// row, takes any pins the newer row holds when box opens it, and retries
// once if the published public keys are still this account's.
func ResealAccount(ctx context.Context, rpc RPC, id Identity, account *Account, box Sealer) error {
	if account == nil || account.Keys.Destroyed() {
		return errors.New("sharedws: no account keys to re-seal")
	}
	for attempt := 0; attempt < 2; attempt++ {
		sealed, err := SealAccountBundle(id, account.Keys, account.Pins, box)
		if err != nil {
			return err
		}
		pub := account.Keys.Public()
		put, err := rpc.PutAccountKeys(ctx, backendrpc.PutAccountKeysRequest{
			SignPublic: pub.SignPublic, KEMPublic: pub.KEMPublic, PrivateBundle: sealed, ExpectedVersion: account.Version,
		})
		if err != nil {
			return fmt.Errorf("sharedws: re-seal account keys: %w", err)
		}
		if put.Updated {
			account.Version = put.Version
			return nil
		}
		cur, err := rpc.GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{})
		if err != nil {
			return fmt.Errorf("sharedws: reload account keys: %w", err)
		}
		if !cur.Found || !samePublic(pub, sharing.PublicKeys{SignPublic: cur.SignPublic, KEMPublic: cur.KEMPublic}) {
			return fmt.Errorf("%w: the server holds different account keys", ErrBundleMismatch)
		}
		if keys, pins, err := openAccountBundle(id, cur.PrivateBundle, box, pub); err == nil {
			keys.Destroy()
			account.Pins.Merge(pins)
		}
		account.Version = cur.Version
	}
	return errors.New("sharedws: account keys changed while re-sealing; try again")
}

// UpdateAccountPins changes the account's pins and publishes them in the
// sealed bundle with compare-and-swap. It starts from the pins the server
// holds (another device may have added some), adds the ones this device
// holds, applies change, and writes only when the result differs from the
// server's. account.Pins holds the published result. The server keeps a
// bounded history of replaced bundles, so callers batch changes and never
// publish a no-op.
func UpdateAccountPins(ctx context.Context, rpc RPC, id Identity, account *Account, box Sealer, change func(*AccountPins) bool) error {
	if account == nil || account.Keys.Destroyed() {
		return errors.New("sharedws: no account keys to update")
	}
	if box == nil {
		return ErrNoPasscode
	}
	pub := account.Keys.Public()
	for attempt := 0; attempt < 3; attempt++ {
		cur, err := rpc.GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{})
		if err != nil {
			return fmt.Errorf("sharedws: load account keys: %w", err)
		}
		if !cur.Found || !samePublic(pub, sharing.PublicKeys{SignPublic: cur.SignPublic, KEMPublic: cur.KEMPublic}) {
			return fmt.Errorf("%w: the server holds different account keys", ErrBundleMismatch)
		}
		keys, server, err := openAccountBundle(id, cur.PrivateBundle, box, pub)
		if err != nil {
			return err
		}
		keys.Destroy()
		next := server.Clone()
		next.Merge(account.Pins)
		if change != nil {
			change(&next)
		}
		if next.Equal(server) {
			account.Pins, account.Version = next, cur.Version
			return nil
		}
		sealed, err := SealAccountBundle(id, account.Keys, next, box)
		if err != nil {
			return err
		}
		put, err := rpc.PutAccountKeys(ctx, backendrpc.PutAccountKeysRequest{
			SignPublic: pub.SignPublic, KEMPublic: pub.KEMPublic, PrivateBundle: sealed, ExpectedVersion: cur.Version,
		})
		if err != nil {
			return fmt.Errorf("sharedws: publish pinned keys: %w", err)
		}
		if put.Updated {
			account.Pins, account.Version = next, put.Version
			return nil
		}
	}
	return errors.New("sharedws: account keys changed while saving pinned keys; try again")
}

// ReloadAccountPins takes the pins the server's bundle holds now (another
// device of the account may have added some since this one loaded it). It
// never writes. Without box it leaves the pins as they are.
func ReloadAccountPins(ctx context.Context, rpc RPC, id Identity, account *Account, box Sealer) error {
	if account == nil || account.Keys.Destroyed() || box == nil {
		return nil
	}
	cur, err := rpc.GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{})
	if err != nil {
		return fmt.Errorf("sharedws: load account keys: %w", err)
	}
	pub := account.Keys.Public()
	if !cur.Found || !samePublic(pub, sharing.PublicKeys{SignPublic: cur.SignPublic, KEMPublic: cur.KEMPublic}) {
		return fmt.Errorf("%w: the server holds different account keys", ErrBundleMismatch)
	}
	keys, pins, err := openAccountBundle(id, cur.PrivateBundle, box, pub)
	if err != nil {
		return err
	}
	keys.Destroy()
	account.Pins.Merge(pins)
	if cur.Version > account.Version {
		account.Version = cur.Version
	}
	return nil
}

// joinLP length-prefixes each part (4-byte big-endian length).
func joinLP(parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += 4 + len(p)
	}
	out := make([]byte, 0, n)
	var lb [4]byte
	for _, p := range parts {
		binary.BigEndian.PutUint32(lb[:], uint32(len(p))) // #nosec G115 -- parts are small.
		out = append(out, lb[:]...)
		out = append(out, p...)
	}
	return out
}

// splitLP decodes exactly want parts written by joinLP.
func splitLP(data []byte, want int) ([][]byte, error) {
	out := make([][]byte, 0, want)
	for i := 0; i < want; i++ {
		if len(data) < 4 {
			return nil, errors.New("truncated length")
		}
		n := binary.BigEndian.Uint32(data[:4])
		data = data[4:]
		if uint64(n) > uint64(len(data)) {
			return nil, errors.New("truncated field")
		}
		out = append(out, data[:n])
		data = data[n:]
	}
	if len(data) != 0 {
		return nil, errors.New("trailing bytes")
	}
	return out, nil
}
