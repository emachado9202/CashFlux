// SPDX-License-Identifier: MIT

package plaid

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

const (
	// syncPageSize is the count asked of each /transactions/sync page; 500 is
	// Plaid's maximum.
	syncPageSize = 500
	// maxSyncPages caps one sync loop so a misbehaving server cannot page the
	// client forever (syncPageSize × maxSyncPages rows at most).
	maxSyncPages = 400
	// maxSyncRestarts caps how often a loop restarts because the data changed
	// while it was paging.
	maxSyncRestarts = 3
)

// ErrTooManyPages means a sync loop hit its page cap before has_more turned
// false. The result would be partial, so none is returned and the cursor is
// not advanced.
var ErrTooManyPages = errors.New("plaid: too many transaction sync pages")

// ErrSyncUnstable means Plaid kept reporting that the data changed during
// paging, more often than maxSyncRestarts.
var ErrSyncUnstable = errors.New("plaid: transactions kept changing during sync")

// SyncResult is every change since a cursor, collapsed into one set: an id is
// in at most one of Added, Modified and Removed, as if the pages had been
// applied in order.
type SyncResult struct {
	Added    []bankfeed.PlaidTransaction
	Modified []bankfeed.PlaidTransaction
	Removed  []bankfeed.RemovedTransaction
	// Accounts are the Item's accounts with their balances, from the last
	// page. Plaid may serve cached balances here.
	Accounts []bankfeed.BankAccountSnapshot
	// NextCursor is where the next sync starts. Store it only once these
	// changes are stored.
	NextCursor string
	// UpdateStatus is Plaid's transactions_update_status, such as
	// bankfeed.PlaidUpdateNotReady.
	UpdateStatus string
}

// Changes is how many transactions the result adds, modifies or removes.
func (r SyncResult) Changes() int { return len(r.Added) + len(r.Modified) + len(r.Removed) }

// Sync fetches every transaction change since cursor (/transactions/sync). An
// empty cursor asks for the Item's whole history. It pages until has_more is
// false; when Plaid reports that the data changed during paging, it starts
// again from cursor, as Plaid's docs require, at most maxSyncRestarts times.
// Only the stored latest cursor or an empty one may be passed: replaying an
// older cursor is not something Plaid documents.
func (c *Client) Sync(ctx context.Context, accessToken, cursor string) (SyncResult, error) {
	for restart := 0; ; restart++ {
		res, err := c.syncLoop(ctx, accessToken, cursor)
		if err == nil {
			return res, nil
		}
		if Code(err) != CodeMutationDuringPagination {
			return SyncResult{}, fmt.Errorf("plaid: transactions sync: %w", err)
		}
		if restart >= maxSyncRestarts {
			return SyncResult{}, fmt.Errorf("plaid: transactions sync: %w", ErrSyncUnstable)
		}
		c.log.InfoContext(ctx, "plaid transactions changed during sync, starting again", "restart", restart+1)
	}
}

// syncLoop runs one paging loop from cursor.
func (c *Client) syncLoop(ctx context.Context, accessToken, cursor string) (SyncResult, error) {
	acc := newSyncAccumulator()
	next := cursor
	for page := 0; page < maxSyncPages; page++ {
		extra := map[string]any{"count": syncPageSize}
		if next != "" {
			extra["cursor"] = next
		}
		var p bankfeed.SyncPage
		if err := c.callToken(ctx, "/transactions/sync", accessToken, extra, &p); err != nil {
			return SyncResult{}, err
		}
		acc.apply(p)
		next = p.NextCursor
		if !p.HasMore {
			return acc.result(next, p), nil
		}
	}
	return SyncResult{}, ErrTooManyPages
}

// syncAccumulator collapses the pages of one loop.
type syncAccumulator struct {
	added    map[string]bankfeed.PlaidTransaction
	modified map[string]bankfeed.PlaidTransaction
	removed  map[string]bankfeed.RemovedTransaction
}

func newSyncAccumulator() *syncAccumulator {
	return &syncAccumulator{added: map[string]bankfeed.PlaidTransaction{}, modified: map[string]bankfeed.PlaidTransaction{},
		removed: map[string]bankfeed.RemovedTransaction{}}
}

// apply folds one page in: a later page's word on an id wins.
func (a *syncAccumulator) apply(p bankfeed.SyncPage) {
	for _, t := range p.Added {
		delete(a.removed, t.TransactionID)
		delete(a.modified, t.TransactionID)
		a.added[t.TransactionID] = t
	}
	for _, t := range p.Modified {
		delete(a.removed, t.TransactionID)
		if _, ok := a.added[t.TransactionID]; ok {
			a.added[t.TransactionID] = t
			continue
		}
		a.modified[t.TransactionID] = t
	}
	for _, r := range p.Removed {
		_, wasAdded := a.added[r.TransactionID]
		delete(a.added, r.TransactionID)
		delete(a.modified, r.TransactionID)
		if wasAdded {
			// Added and removed within this loop: the device never needs it.
			continue
		}
		a.removed[r.TransactionID] = r
	}
}

func (a *syncAccumulator) result(next string, last bankfeed.SyncPage) SyncResult {
	return SyncResult{
		Added:        sortedTxns(a.added),
		Modified:     sortedTxns(a.modified),
		Removed:      sortedRemoved(a.removed),
		Accounts:     last.Accounts,
		NextCursor:   next,
		UpdateStatus: last.TransactionsUpdateStatus,
	}
}

func sortedTxns(m map[string]bankfeed.PlaidTransaction) []bankfeed.PlaidTransaction {
	out := make([]bankfeed.PlaidTransaction, 0, len(m))
	for _, t := range m {
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TransactionID < out[j].TransactionID })
	return out
}

func sortedRemoved(m map[string]bankfeed.RemovedTransaction) []bankfeed.RemovedTransaction {
	out := make([]bankfeed.RemovedTransaction, 0, len(m))
	for _, r := range m {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TransactionID < out[j].TransactionID })
	return out
}
