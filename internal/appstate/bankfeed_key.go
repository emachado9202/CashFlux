// SPDX-License-Identifier: MIT

package appstate

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// BankInboxKeyPrefix starts the appkv keys that hold the household's bank inbox
// key pair (docs/BANK_FEED_PLAID.md).
//
// The pair lives in the dataset, not on the device, because every device of the
// household must open the items the server seals to it. appkv rows are ordinary
// synced records: they travel in the record log and the snapshots, which sync
// always encrypts with the household's keys, they are stored with the rest of
// the dataset under its at-rest protection, and an exported data file carries
// them.
//
// Each pair is stored under its own key, named by its public key's fingerprint,
// so two devices that each made one before syncing write two different records
// rather than two values of one record, which sync would hold for a person to
// settle. Every device then uses the pair the server registered, or the one
// with the smallest key while none is; see EnsureBankInboxKey.
const BankInboxKeyPrefix = "cashflux:bankfeed:inbox-key:"

// bankInboxKeyName is the appkv key a pair is stored under.
func bankInboxKeyName(public []byte) string {
	sum := sha256.Sum256(public)
	return BankInboxKeyPrefix + hex.EncodeToString(sum[:8])
}

// ErrBankInboxKeyNotHeld is returned when the server registered an inbox key
// whose private half is not in the dataset: an older backup was restored, or
// the key belongs to somebody else. Nothing the server sealed can be opened.
var ErrBankInboxKeyNotHeld = errors.New("appstate: this data does not hold the bank inbox key the server registered")

type storedInboxKey struct {
	name string
	pair bankfeed.InboxKeyPair
}

// bankInboxKeys returns the readable pairs in the dataset, smallest key first.
func (a *App) bankInboxKeys() ([]storedInboxKey, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	rows, err := a.store.Records()
	if err != nil {
		return nil, fmt.Errorf("appstate: read bank inbox keys: %w", err)
	}
	var out []storedInboxKey
	for _, row := range rows {
		if row.Table != "appkv" || !strings.HasPrefix(row.ID, BankInboxKeyPrefix) {
			continue
		}
		var text string
		if err := json.Unmarshal(row.Value, &text); err != nil {
			a.log.Warn("bank inbox key unreadable", "err", err)
			continue
		}
		var pair bankfeed.InboxKeyPair
		if err := json.Unmarshal([]byte(text), &pair); err != nil || len(pair.Private) == 0 ||
			len(pair.Public) == 0 || bankInboxKeyName(pair.Public) != row.ID {
			a.log.Warn("bank inbox key unreadable", "key", row.ID)
			continue
		}
		out = append(out, storedInboxKey{name: row.ID, pair: pair})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// BankInboxKey returns the household's bank inbox key pair, and false when the
// dataset holds none yet.
func (a *App) BankInboxKey() (bankfeed.InboxKeyPair, bool) {
	keys, err := a.bankInboxKeys()
	if err != nil {
		a.logErr("bank inbox key", err)
		return bankfeed.InboxKeyPair{}, false
	}
	if len(keys) == 0 {
		return bankfeed.InboxKeyPair{}, false
	}
	return keys[0].pair, true
}

// EnsureBankInboxKey returns the household's bank inbox key pair. A device
// should call it only after a sync of the workspace, so it finds the pairs other
// devices made.
//
// registered is the public key the server seals to. When the dataset holds that
// pair it is returned and the others, which nothing is sealed to, are removed.
// When it does not, ErrBankInboxKeyNotHeld is returned and nothing changes.
//
// With registered empty, the pair with the smallest key is returned, so devices
// that each made one before they synced choose the same, and one is made when
// there is none. No pair is removed then: another device may be registering it.
func (a *App) EnsureBankInboxKey(registered []byte) (bankfeed.InboxKeyPair, error) {
	if err := a.roleGuard(); err != nil {
		return bankfeed.InboxKeyPair{}, err
	}
	keys, err := a.bankInboxKeys()
	if err != nil {
		return bankfeed.InboxKeyPair{}, err
	}
	if len(registered) > 0 {
		return a.registeredInboxKey(keys, registered)
	}
	if len(keys) > 0 {
		return keys[0].pair, nil
	}
	pair, err := bankfeed.GenerateInboxKeyPair()
	if err != nil {
		return bankfeed.InboxKeyPair{}, fmt.Errorf("appstate: make the bank inbox key: %w", err)
	}
	if err := a.putBankInboxKey(pair); err != nil {
		return bankfeed.InboxKeyPair{}, err
	}
	a.log.Info("bank inbox key created")
	return pair, nil
}

// registeredInboxKey picks the registered pair out of keys and removes the rest.
func (a *App) registeredInboxKey(keys []storedInboxKey, registered []byte) (bankfeed.InboxKeyPair, error) {
	at := slices.IndexFunc(keys, func(k storedInboxKey) bool { return bytes.Equal(k.pair.Public, registered) })
	if at < 0 {
		return bankfeed.InboxKeyPair{}, ErrBankInboxKeyNotHeld
	}
	for i, extra := range keys {
		if i == at {
			continue
		}
		if err := a.store.DeleteKV(extra.name); err != nil {
			return bankfeed.InboxKeyPair{}, fmt.Errorf("appstate: remove an extra bank inbox key: %w", err)
		}
	}
	return keys[at].pair, nil
}

// RestoreBankInboxKey puts back a pair the dataset held before its contents
// were replaced, by restoring an older backup for example.
func (a *App) RestoreBankInboxKey(pair bankfeed.InboxKeyPair) error {
	if err := a.roleGuard(); err != nil {
		return err
	}
	if err := a.putBankInboxKey(pair); err != nil {
		return err
	}
	a.log.Info("bank inbox key put back")
	return nil
}

func (a *App) putBankInboxKey(pair bankfeed.InboxKeyPair) error {
	encoded, err := json.Marshal(pair)
	if err != nil {
		return fmt.Errorf("appstate: encode the bank inbox key: %w", err)
	}
	if err := a.store.SetKV(bankInboxKeyName(pair.Public), string(encoded)); err != nil {
		return fmt.Errorf("appstate: save the bank inbox key: %w", err)
	}
	return nil
}
