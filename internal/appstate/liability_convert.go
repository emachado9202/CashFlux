// SPDX-License-Identifier: MIT

package appstate

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/liabconvert"
	"github.com/monstercameron/CashFlux/internal/store"
)

// LiabilityConversion is what ConvertPositiveOwedDebts did: the debts it moved to the
// negative-owed convention, and the ones it left as they were because a row's sign could
// not be told from how it was written.
type LiabilityConversion struct {
	Converted []domain.Account
	Held      []HeldDebt
}

// HeldDebt is a debt left under the positive-owed convention, with the rows that hold it.
type HeldDebt struct {
	Account domain.Account
	Rows    []liabconvert.HeldRow
}

// ConvertPositiveOwedDebts moves every debt still kept under the positive-owed convention
// to the negative-owed one every new debt uses (see package liabconvert), so a charge on it
// grows the debt. See ConvertPositiveOwedDebtsIn for how it is written.
func (a *App) ConvertPositiveOwedDebts() (LiabilityConversion, error) {
	if err := a.ready(); err != nil {
		return LiabilityConversion{}, err
	}
	if err := a.roleGuard(); err != nil {
		return LiabilityConversion{}, err
	}
	out, err := ConvertPositiveOwedDebtsIn(a.store)
	if len(out.Converted) > 0 {
		a.fireTxnMutated()
	}
	return out, err
}

// ConvertPositiveOwedDebtsIn converts the positive-owed debts held in db. Each account is
// written in its own atomic commit through the change journal, so the conversion reaches
// sync like any edit, and the writes are deterministic: two devices converting the same
// records write the same bytes. A debt with a row whose sign cannot be told is left
// untouched and reported. Nothing to convert is not an error.
func ConvertPositiveOwedDebtsIn(db *store.SQLiteStore) (LiabilityConversion, error) {
	var out LiabilityConversion
	accounts, err := db.ListAccounts()
	if err != nil {
		return out, fmt.Errorf("convert debts: read accounts: %w", err)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].ID < accounts[j].ID })
	var pending []domain.Account
	for _, ac := range accounts {
		if liabconvert.Needs(ac) {
			pending = append(pending, ac)
		}
	}
	if len(pending) == 0 {
		return out, nil
	}
	txns, err := db.ListTransactions()
	if err != nil {
		return out, fmt.Errorf("convert debts: read transactions: %w", err)
	}
	snapshots, err := db.ListAllBalanceSnapshots()
	if err != nil {
		return out, fmt.Errorf("convert debts: read balance snapshots: %w", err)
	}
	receipts, err := db.ListAllTransferReceipts()
	if err != nil {
		return out, fmt.Errorf("convert debts: read transfer receipts: %w", err)
	}
	for _, ac := range pending {
		plan, err := liabconvert.Convert(ac, txns, snapshots)
		if err != nil {
			return out, err
		}
		if len(plan.Held) > 0 {
			out.Held = append(out.Held, HeldDebt{Account: ac, Rows: plan.Held})
			continue
		}
		changes, err := liabilityConversionChanges(ac, plan, txns, snapshots, receipts)
		if err != nil {
			return out, err
		}
		if err := db.ReplayChangesExpected(changes); err != nil {
			return out, fmt.Errorf("convert debts: commit %q: %w", ac.ID, err)
		}
		out.Converted = append(out.Converted, plan.Account)
	}
	return out, nil
}

// liabilityConversionChanges is the expected-state write for one planned account: the
// account, every rewritten transaction and snapshot, and every transfer receipt that holds a
// copy of a rewritten transaction, so a retried transfer still matches what was stored.
func liabilityConversionChanges(ac domain.Account, plan liabconvert.Plan, txns []domain.Transaction,
	snapshots []domain.BalanceSnapshot, receipts []store.TransferOperationReceipt) ([]store.RecordChange, error) {
	var changes []store.RecordChange
	add := func(table, id string, before, after any) error {
		b, err := json.Marshal(before)
		if err != nil {
			return fmt.Errorf("convert debts: encode %s %q: %w", table, id, err)
		}
		f, err := json.Marshal(after)
		if err != nil {
			return fmt.Errorf("convert debts: encode %s %q: %w", table, id, err)
		}
		changes = append(changes, store.RecordChange{Table: table, ID: id, Before: b, After: f})
		return nil
	}
	if err := add("accounts", ac.ID, ac, plan.Account); err != nil {
		return nil, err
	}
	priorTxn := make(map[string]domain.Transaction, len(txns))
	for _, t := range txns {
		priorTxn[t.ID] = t
	}
	rewritten := make(map[string]domain.Transaction, len(plan.Transactions))
	for _, t := range plan.Transactions {
		rewritten[t.ID] = t
		if err := add("transactions", t.ID, priorTxn[t.ID], t); err != nil {
			return nil, err
		}
	}
	priorSnap := make(map[string]domain.BalanceSnapshot, len(snapshots))
	for _, s := range snapshots {
		priorSnap[s.ID] = s
	}
	for _, s := range plan.Snapshots {
		if err := add("balance_snapshots", s.ID, priorSnap[s.ID], s); err != nil {
			return nil, err
		}
	}
	for _, r := range receipts {
		next := make([]domain.Transaction, len(r.Transactions))
		changed := false
		for i, t := range r.Transactions {
			if n, ok := rewritten[t.ID]; ok {
				t, changed = n, true
			}
			next[i] = t
		}
		if changed {
			if err := add("transfer_operations", r.ID, r.Transactions, next); err != nil {
				return nil, err
			}
		}
	}
	return changes, nil
}
