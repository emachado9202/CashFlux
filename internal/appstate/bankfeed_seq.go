// SPDX-License-Identifier: MIT

package appstate

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// BankSeqPrefix starts the appkv keys that record how far the household has
// applied each bank login's change stream (docs/BANK_FEED_PLAID.md).
//
// The position lives in the synced dataset, not on the device: a device that
// applies a login's next item must know which items another device already
// applied and acknowledged. Each position is its own record,
// BankSeqPrefix + <login> + ":" + <seq>, and a login's position is the largest
// one recorded. Records are only ever created or removed, never changed, and
// their value is the seq itself, so two devices recording the same position
// write the same record, and two devices recording different ones write two
// records rather than two values of one record, which sync would hold for a
// person to settle. Seqs only grow on the server, so the largest one wins.
//
// The records are bookkeeping the bank feed keeps by itself, kept out of undo
// and the activity feed like the inbox key records.
const BankSeqPrefix = "cashflux:bankfeed:seq:"

// bankSeqKey is the appkv key of one recorded position.
func bankSeqKey(enrollmentID string, seq int64) string {
	return BankSeqPrefix + enrollmentID + ":" + strconv.FormatInt(seq, 10)
}

// bankSeqRecords returns the recorded positions of a login by key.
func (a *App) bankSeqRecords(enrollmentID string) (map[string]int64, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	rows, err := a.store.Records()
	if err != nil {
		return nil, fmt.Errorf("appstate: read bank stream positions: %w", err)
	}
	prefix := BankSeqPrefix + enrollmentID + ":"
	out := map[string]int64{}
	for _, row := range rows {
		if row.Table != "appkv" || !strings.HasPrefix(row.ID, prefix) {
			continue
		}
		seq, err := strconv.ParseInt(strings.TrimPrefix(row.ID, prefix), 10, 64)
		if err != nil || seq < 0 {
			a.log.Warn("bank stream position unreadable", "enrollment", enrollmentID)
			continue
		}
		out[row.ID] = seq
	}
	return out, nil
}

// BankStreamPosition is how far the household has applied a login's change
// stream: the largest position recorded for it.
func (a *App) BankStreamPosition(enrollmentID string) (bankfeed.StreamPosition, error) {
	recs, err := a.bankSeqRecords(enrollmentID)
	if err != nil {
		return bankfeed.StreamPosition{}, err
	}
	var pos bankfeed.StreamPosition
	for _, seq := range recs {
		if !pos.Known || seq > pos.Seq {
			pos = bankfeed.StreamPosition{Seq: seq, Known: true}
		}
	}
	return pos, nil
}

// RecordBankStreamPosition records that the household applied a login's
// stream up to seq. A position already recorded past seq is kept, since the
// server's seqs only grow. The new record is written before the login's
// smaller records are removed, so a write cut short still leaves the largest.
func (a *App) RecordBankStreamPosition(enrollmentID string, seq int64) error {
	if err := a.roleGuard(); err != nil {
		return err
	}
	if strings.TrimSpace(enrollmentID) == "" || strings.Contains(enrollmentID, ":") || seq < 0 {
		return fmt.Errorf("appstate: record bank stream position: invalid login or seq")
	}
	recs, err := a.bankSeqRecords(enrollmentID)
	if err != nil {
		return err
	}
	top := seq
	for _, s := range recs {
		top = max(top, s)
	}
	key := bankSeqKey(enrollmentID, top)
	if _, ok := recs[key]; !ok {
		if err := a.store.SetKV(key, strconv.FormatInt(top, 10)); err != nil {
			return fmt.Errorf("appstate: record bank stream position: %w", err)
		}
	}
	for other := range recs {
		if other == key {
			continue
		}
		if err := a.store.DeleteKV(other); err != nil {
			return fmt.Errorf("appstate: remove an old bank stream position: %w", err)
		}
	}
	return nil
}
