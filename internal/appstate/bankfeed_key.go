// SPDX-License-Identifier: MIT

package appstate

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// BankInboxKeyPrefix starts the appkv keys that hold the household's bank inbox
// key pair (docs/TELLER_BANK_FEED.md).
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
// settle. Every device then uses the pair with the smallest key, and
// EnsureBankInboxKey removes the others.
const BankInboxKeyPrefix = "cashflux:bankfeed:inbox-key:"

// bankInboxKeyName is the appkv key a pair is stored under.
func bankInboxKeyName(public []byte) string {
	sum := sha256.Sum256(public)
	return BankInboxKeyPrefix + hex.EncodeToString(sum[:8])
}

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

// EnsureBankInboxKey returns the household's bank inbox key pair, making one and
// saving it in the dataset when there is none. When devices made pairs of their
// own before they synced, the one every device chooses is kept and the others
// are removed. A device should call it only after its first sync of the
// workspace, so it finds a pair another device already made.
func (a *App) EnsureBankInboxKey() (bankfeed.InboxKeyPair, error) {
	if err := a.roleGuard(); err != nil {
		return bankfeed.InboxKeyPair{}, err
	}
	keys, err := a.bankInboxKeys()
	if err != nil {
		return bankfeed.InboxKeyPair{}, err
	}
	if len(keys) > 0 {
		for _, extra := range keys[1:] {
			if err := a.store.DeleteKV(extra.name); err != nil {
				return bankfeed.InboxKeyPair{}, fmt.Errorf("appstate: remove an extra bank inbox key: %w", err)
			}
		}
		return keys[0].pair, nil
	}
	pair, err := bankfeed.GenerateInboxKeyPair()
	if err != nil {
		return bankfeed.InboxKeyPair{}, fmt.Errorf("appstate: make the bank inbox key: %w", err)
	}
	encoded, err := json.Marshal(pair)
	if err != nil {
		return bankfeed.InboxKeyPair{}, fmt.Errorf("appstate: encode the bank inbox key: %w", err)
	}
	if err := a.store.SetKV(bankInboxKeyName(pair.Public), string(encoded)); err != nil {
		return bankfeed.InboxKeyPair{}, fmt.Errorf("appstate: save the bank inbox key: %w", err)
	}
	a.log.Info("bank inbox key created")
	return pair, nil
}
