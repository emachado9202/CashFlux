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

// bundleLabel domain-separates the plaintext of an account private bundle.
const bundleLabel = "cfshare/account-bundle/v1"

// Identity names the account a device is signed in as on one server.
// ServerID must be the server's stable identity, byte-identical on every
// device, never a URL fallback.
type Identity struct {
	ServerID string
	UserID   string
}

func (id Identity) valid() bool {
	return strings.TrimSpace(id.ServerID) != "" && strings.TrimSpace(id.UserID) != ""
}

// Account is an account's private keys together with the server version of
// the published row, needed for compare-and-swap updates.
type Account struct {
	Keys    *sharing.AccountKeys
	Version int64
}

// BindBundle prefixes the private key bytes with the bundle label, server ID
// and user ID, so the sealed bundle only opens as this account's keys.
func BindBundle(id Identity, private []byte) []byte {
	return joinLP([]byte(bundleLabel), []byte(id.ServerID), []byte(id.UserID), private)
}

// UnbindBundle checks the label, server ID and user ID bound by BindBundle
// and returns the private key bytes. A mismatch matches ErrBundleMismatch.
func UnbindBundle(id Identity, plain []byte) ([]byte, error) {
	parts, err := splitLP(plain, 4)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBundleMismatch, err)
	}
	if string(parts[0]) != bundleLabel || string(parts[1]) != id.ServerID || string(parts[2]) != id.UserID {
		return nil, fmt.Errorf("%w: bundle is bound to another server or account", ErrBundleMismatch)
	}
	return parts[3], nil
}

// SealAccountBundle binds and seals keys for upload.
func SealAccountBundle(id Identity, keys *sharing.AccountKeys, box Sealer) ([]byte, error) {
	if box == nil {
		return nil, ErrNoPasscode
	}
	private := keys.MarshalPrivate()
	defer clear(private)
	bound := BindBundle(id, private)
	defer clear(bound)
	sealed, err := box.Seal(bound)
	if err != nil {
		return nil, fmt.Errorf("sharedws: seal account bundle: %w", err)
	}
	return sealed, nil
}

// openAccountBundle opens, unbinds and parses a sealed bundle and checks it
// against the published public keys.
func openAccountBundle(id Identity, sealed []byte, box Sealer, published sharing.PublicKeys) (*sharing.AccountKeys, error) {
	if box == nil {
		return nil, ErrNoPasscode
	}
	plain, err := box.Open(sealed)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBundleUnreadable, err)
	}
	defer clear(plain)
	private, err := UnbindBundle(id, plain)
	if err != nil {
		return nil, err
	}
	return keysMatching(private, published)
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

// LoadOrCreateAccount returns the account's keys, creating and publishing
// them the first time. cachedPrivate, when non-nil, is this device's local
// copy of the private key bytes (kept encrypted at rest by the caller); it
// lets a device whose passcode no longer opens the server bundle — for
// example after a passcode change that crashed before re-sealing — recover
// and re-seal under the current passcode. box may be nil when the passcode
// is unknown; then only the local copy can be used.
//
// The lifecycle is:
//   - Found and opens with box: use it.
//   - Found, does not open, local copy matches the public keys: use the local
//     copy and re-seal the bundle under box when box is available.
//   - Found, does not open, no usable local copy: ErrBundleUnreadable. Keys
//     are never regenerated over an existing row.
//   - Not found: generate, seal and publish with compare-and-swap; if another
//     device won the race, adopt the server's row instead.
func LoadOrCreateAccount(ctx context.Context, rpc RPC, id Identity, box Sealer, cachedPrivate []byte) (*Account, error) {
	if !id.valid() {
		return nil, ErrInvalidBinding
	}
	for attempt := 0; attempt < 2; attempt++ {
		resp, err := rpc.GetAccountKeys(ctx, backendrpc.GetAccountKeysRequest{})
		if err != nil {
			return nil, fmt.Errorf("sharedws: load account keys: %w", err)
		}
		if resp.Found {
			return adoptPublished(ctx, rpc, id, box, cachedPrivate, resp)
		}
		if box == nil {
			return nil, ErrNoPasscode
		}
		keys, err := sharing.GenerateAccountKeys()
		if err != nil {
			return nil, fmt.Errorf("sharedws: generate account keys: %w", err)
		}
		sealed, err := SealAccountBundle(id, keys, box)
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
			return &Account{Keys: keys, Version: put.Version}, nil
		}
		// Another device published first; adopt its keys on the next pass.
		keys.Destroy()
	}
	return nil, errors.New("sharedws: account keys changed while publishing; try again")
}

func adoptPublished(ctx context.Context, rpc RPC, id Identity, box Sealer, cachedPrivate []byte, resp backendrpc.GetAccountKeysResponse) (*Account, error) {
	published := sharing.PublicKeys{SignPublic: resp.SignPublic, KEMPublic: resp.KEMPublic}
	if box != nil {
		keys, err := openAccountBundle(id, resp.PrivateBundle, box, published)
		if err == nil {
			return &Account{Keys: keys, Version: resp.Version}, nil
		}
		if errors.Is(err, ErrBundleMismatch) || len(cachedPrivate) == 0 {
			return nil, err
		}
	}
	if len(cachedPrivate) == 0 {
		if box == nil {
			return nil, ErrNoPasscode
		}
		return nil, ErrBundleUnreadable
	}
	keys, err := keysMatching(cachedPrivate, published)
	if err != nil {
		return nil, err
	}
	account := &Account{Keys: keys, Version: resp.Version}
	if box != nil {
		// The local copy is authoritative for this account's keys and the
		// server bundle is sealed under an older passcode: re-seal it now.
		if err := ResealAccount(ctx, rpc, id, account, box); err != nil {
			return account, fmt.Errorf("sharedws: account keys loaded but could not be re-sealed: %w", err)
		}
	}
	return account, nil
}

// ResealAccount re-encrypts the account bundle under box (the new passcode)
// with compare-and-swap. On a lost race it reloads the row and retries once
// if the published public keys are still this account's.
func ResealAccount(ctx context.Context, rpc RPC, id Identity, account *Account, box Sealer) error {
	if account == nil || account.Keys.Destroyed() {
		return errors.New("sharedws: no account keys to re-seal")
	}
	for attempt := 0; attempt < 2; attempt++ {
		sealed, err := SealAccountBundle(id, account.Keys, box)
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
		account.Version = cur.Version
	}
	return errors.New("sharedws: account keys changed while re-sealing; try again")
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
