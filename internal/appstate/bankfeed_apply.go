// SPDX-License-Identifier: MIT

package appstate

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/auditview"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/workflow"
)

// BankAccountImport is what one inbox item changed on one linked account.
type BankAccountImport struct {
	// AccountID is the CashFlux account, ExternalAccountID the bank's.
	AccountID         string
	ExternalAccountID string
	// Added counts new bank rows, and Categorized how many of them a rule, a
	// workflow or the bank's own category filed.
	Added       int
	Categorized int
	// Updated counts rows that followed the bank (amount, date, status,
	// description), rows recognised as a bank row, and pending rows the bank
	// reissued when they posted.
	Updated int
	// Removed counts pending rows the bank dropped.
	Removed int
	// KeptForReview counts pending rows the bank dropped that someone had
	// worked on; they stay for a person to decide.
	KeptForReview int
	// DuplicatesRemoved counts second copies of a bank row, written by two
	// devices that imported before they synced.
	DuplicatesRemoved int
	// Skipped counts rows the bank sent that could not be read, or whose
	// record already holds a row on another account.
	Skipped int
	// Anchored is true when this item brought the account's first bank rows and
	// its opening balance was set so its balance equals the bank's.
	Anchored bool
	// Drift is how far the account's posted balance is from the bank's ledger
	// balance, in minor units of the account's currency, when HasDrift is true
	// (the bank sent a balance). Positive means CashFlux shows more.
	Drift    int64
	HasDrift bool
}

// BankImportResult is what one inbox item changed in the household's data.
type BankImportResult struct {
	EnrollmentID string
	// Accounts has one entry per linked account the item covered, by account id.
	Accounts []BankAccountImport
	// Unlinked are bank accounts in the item no CashFlux account is linked to.
	Unlinked []bankfeed.BankAccountSnapshot
	// WorkflowsNotRun counts enabled "transaction added" workflows that need
	// more than the row itself (dataset-wide figures, or a task that resolves
	// itself) and so did not run on bank rows.
	WorkflowsNotRun int
	// PaymentsLinked counts debt payments, imported as a row leaving one
	// account and a row arriving on the card or loan, that were linked as one
	// transfer so neither counts as income or spending.
	PaymentsLinked int
}

// Added is the number of new bank rows across accounts.
func (r BankImportResult) Added() int {
	n := 0
	for _, a := range r.Accounts {
		n += a.Added
	}
	return n
}

// Categorized is the number of new bank rows filed automatically.
func (r BankImportResult) Categorized() int {
	n := 0
	for _, a := range r.Accounts {
		n += a.Categorized
	}
	return n
}

// ApplyBankPayload writes an opened inbox item into the household's data.
//
// It plans the item with bankfeed.PlanPayload against the accounts and
// transactions in the dataset and writes every change in one commit of ordinary
// record changes, so it syncs like any edit and undoes as one step. New rows are
// filed by the household's rules, then by the bank's own category when it means
// exactly one existing category, then by row-level workflows.
//
// Everything written to a bank row is derived from the item and the synced
// dataset, never from the device or the clock, so two devices applying the same
// item write the same records. Applying an item again changes nothing.
func (a *App) ApplyBankPayload(p bankfeed.InboxPayload) (BankImportResult, error) {
	result := BankImportResult{EnrollmentID: p.EnrollmentID}
	if err := a.roleGuard(); err != nil {
		return result, err
	}
	accounts, err := a.store.ListAccounts()
	if err != nil {
		return result, fmt.Errorf("appstate: bank import: read accounts: %w", err)
	}
	txns, err := a.store.ListTransactions()
	if err != nil {
		return result, fmt.Errorf("appstate: bank import: read transactions: %w", err)
	}
	plan := bankfeed.PlanPayload(p, accounts, txns)
	result.Unlinked = plan.Unlinked
	stored, err := a.storedRecords("accounts", "transactions", "appkv")
	if err != nil {
		return result, err
	}
	workflows, notRun := bankRowWorkflows(a.Workflows())
	result.WorkflowsNotRun = notRun
	w := bankWrite{stored: stored, used: make(map[string]bool, len(txns)),
		wrote: map[string]domain.Transaction{}, removed: map[string]bool{}}
	for _, t := range txns {
		w.used[t.ID] = true
	}
	categories := a.Categories()
	var added []domain.Transaction
	var addedTo []int
	hints := map[string]string{}
	for i, ap := range plan.Accounts {
		ai := BankAccountImport{AccountID: ap.Account.ID, ExternalAccountID: ap.Account.BankLink.ExternalAccountID,
			Skipped: ap.Skipped, KeptForReview: len(ap.Plan.Keep)}
		post := map[string]domain.Transaction{}
		hadBankRows := false
		for _, t := range txns {
			if t.AccountID == ap.Account.ID {
				post[t.ID] = t
				hadBankRows = hadBankRows || t.ExternalID != ""
			}
		}
		for _, t := range ap.Plan.Duplicates {
			if err := w.remove(t); err != nil {
				return result, err
			}
			delete(post, t.ID)
			ai.DuplicatesRemoved++
		}
		for _, t := range ap.Plan.Delete {
			if err := w.remove(t); err != nil {
				return result, err
			}
			delete(post, t.ID)
			ai.Removed++
		}
		for _, u := range ap.Plan.Update {
			if err := w.put(u.After); err != nil {
				return result, err
			}
			post[u.After.ID] = u.After
			ai.Updated++
		}
		for _, r := range ap.Plan.Replace {
			next := r.New.Transaction
			if w.used[next.ID] {
				ai.Skipped++
				continue
			}
			if strings.TrimSpace(next.CategoryID) == "" {
				next = a.categorizeBankRow(next, r.New.CategoryHint, categories)
			}
			hints[next.ID] = r.New.CategoryHint
			if err := w.remove(r.Old); err != nil {
				return result, err
			}
			if err := w.put(next); err != nil {
				return result, err
			}
			delete(post, r.Old.ID)
			post[next.ID] = next
			ai.Updated++
		}
		for _, m := range ap.Plan.Add {
			next := m.Transaction
			if w.used[next.ID] {
				ai.Skipped++
				continue
			}
			w.used[next.ID] = true
			next = a.categorizeBankRow(next, m.CategoryHint, categories)
			hints[next.ID] = m.CategoryHint
			added = append(added, next)
			addedTo = append(addedTo, i)
			post[next.ID] = next
			ai.Added++
		}
		if err := a.anchorBankAccount(&w, ap, &ai, hadBankRows, post, p.FetchedAt); err != nil {
			return result, err
		}
		result.Accounts = append(result.Accounts, ai)
	}
	if err := linkBankPayments(&w, accounts, txns, added, hints, &result); err != nil {
		return result, err
	}
	var effects importEffects
	if len(added) > 0 {
		// Rule hits are not credited: each device would stamp the rule with its
		// own time, and two devices importing the same item would then disagree.
		effects, err = a.planImportEffectsFor(workflows, added, nil, nil)
		if err != nil {
			return result, fmt.Errorf("appstate: bank import: plan workflows: %w", err)
		}
		for j, t := range added {
			if err := w.put(t); err != nil {
				return result, err
			}
			if strings.TrimSpace(t.CategoryID) != "" {
				result.Accounts[addedTo[j]].Categorized++
			}
		}
	}
	changes := store.CoalesceChanges(append(w.changes, effects.changes...))
	if len(changes) == 0 {
		return result, nil
	}
	auditview.SetSessionActor(auditview.ActorImport)
	defer func() { auditview.CaptureNow(); auditview.SetSessionActor("") }()
	if err := a.store.ReplayChangesExpected(changes); err != nil {
		return result, fmt.Errorf("appstate: bank import: commit: %w", err)
	}
	a.fireTxnMutated()
	a.publishImportNotices(effects.notices)
	a.logBankImport(result)
	return result, nil
}

// anchorBankAccount sets the opening balance of an account receiving its first
// bank rows so its balance equals the bank's ledger balance; later imports only
// measure the drift, so an opening a person corrected is never moved again.
//
// An account the bank has sent no rows for yet is anchored on every item that
// brings its balance. Plaid often sends a loan or mortgage with a balance and
// no transactions; its balance then follows the bank's.
//
// When the account's balance agrees with the bank's, the balance counts as
// confirmed at the item's FetchedAt, so a bank-fed account is not flagged as
// out of date. The time comes from the item, never the clock, so every device
// applying it writes the same record.
func (a *App) anchorBankAccount(w *bankWrite, ap bankfeed.AccountPlan, ai *BankAccountImport, hadBankRows bool, post map[string]domain.Transaction, fetchedAt time.Time) error {
	if !ap.HasBalance {
		return nil
	}
	rows := make([]domain.Transaction, 0, len(post))
	for _, t := range post {
		rows = append(rows, t)
	}
	next := ap.Account
	if !hadBankRows {
		opening, err := bankfeed.AnchorOpening(ap.Account, ap.BankBalance, rows)
		if err != nil {
			return fmt.Errorf("appstate: bank import: anchor %q: %w", ap.Account.ID, err)
		}
		ai.Anchored, ai.HasDrift = true, true
		next.OpeningBalance = opening
	} else {
		drift, err := bankfeed.Drift(ap.Account, ap.BankBalance, rows)
		if err != nil {
			return fmt.Errorf("appstate: bank import: drift %q: %w", ap.Account.ID, err)
		}
		ai.Drift, ai.HasDrift = drift, true
	}
	if ai.Drift == 0 && fetchedAt.After(next.BalanceAsOf) {
		next.BalanceAsOf = fetchedAt.UTC()
	}
	if next.OpeningBalance == ap.Account.OpeningBalance && next.BalanceAsOf.Equal(ap.Account.BalanceAsOf) {
		return nil
	}
	return w.change("accounts", next.ID, next)
}

// categorizeBankRow files a new bank row the way other imports are filed: by
// the household's rules, then by Plaid's own category when it means exactly one
// existing category (bankfeed.CategoryForPlaidHint). The description stays the
// bank's, because the next fetch rewrites it from the bank; a renaming rule
// would otherwise flip it back and forth on every import.
func (a *App) categorizeBankRow(t domain.Transaction, hint string, categories []domain.Category) domain.Transaction {
	desc := t.Desc
	t = a.AutoCategorizeTransaction(t)
	t.Desc = desc
	if strings.TrimSpace(t.CategoryID) == "" {
		if id, ok := bankfeed.CategoryForPlaidHint(hint, categories); ok {
			t.CategoryID = id
		}
	}
	return t
}

// bankRowWorkflows keeps the "transaction added" workflows that need only the
// row itself. The others read dataset-wide figures, which depend on the moment
// and the device, or resolve tasks as rows arrive; they do not run on bank rows,
// so two devices importing the same item file its rows the same way.
func bankRowWorkflows(all []workflow.Workflow) (local []workflow.Workflow, notRun int) {
	for _, w := range all {
		if !w.Enabled || !workflow.Match(w.Trigger, workflow.TriggerTxnAdded) {
			continue
		}
		if !localImportWorkflow(w) {
			notRun++
			continue
		}
		local = append(local, w)
	}
	return local, notRun
}

// storedRecords returns the stored JSON of every record in the given tables,
// by table then id, so a guarded commit compares against the exact bytes.
func (a *App) storedRecords(tables ...string) (map[string]map[string]json.RawMessage, error) {
	rows, err := a.store.Records()
	if err != nil {
		return nil, fmt.Errorf("appstate: read stored records: %w", err)
	}
	out := make(map[string]map[string]json.RawMessage, len(tables))
	for _, t := range tables {
		out[t] = map[string]json.RawMessage{}
	}
	for _, r := range rows {
		if m, ok := out[r.Table]; ok {
			m[r.ID] = r.Value
		}
	}
	return out, nil
}

// bankWrite collects one bank import's record changes against the stored
// records they replace.
type bankWrite struct {
	stored  map[string]map[string]json.RawMessage
	used    map[string]bool
	changes []store.RecordChange
	// wrote and removed are the transactions this import has written and
	// deleted so far, by id, so a later step sees the ledger as it will be.
	wrote   map[string]domain.Transaction
	removed map[string]bool
}

func (w *bankWrite) change(table, id string, after any) error {
	c := store.RecordChange{Table: table, ID: id, Before: w.stored[table][id]}
	if after != nil {
		encoded, err := json.Marshal(after)
		if err != nil {
			return fmt.Errorf("appstate: bank import: encode %s %q: %w", table, id, err)
		}
		c.After = encoded
	}
	w.changes = append(w.changes, c)
	return nil
}

func (w *bankWrite) put(t domain.Transaction) error {
	t.NormalizeOwners()
	w.used[t.ID] = true
	w.wrote[t.ID] = t
	delete(w.removed, t.ID)
	return w.change("transactions", t.ID, t)
}

func (w *bankWrite) remove(t domain.Transaction) error {
	delete(w.wrote, t.ID)
	w.removed[t.ID] = true
	return w.change("transactions", t.ID, nil)
}

func (a *App) logBankImport(r BankImportResult) {
	var updated, removed, kept, duplicates, skipped, anchored int
	for _, ai := range r.Accounts {
		updated += ai.Updated
		removed += ai.Removed
		kept += ai.KeptForReview
		duplicates += ai.DuplicatesRemoved
		skipped += ai.Skipped
		if ai.Anchored {
			anchored++
		}
	}
	a.log.Info("bank import applied", "enrollment", r.EnrollmentID, "accounts", len(r.Accounts),
		"added", r.Added(), "categorized", r.Categorized(), "updated", updated, "removed", removed,
		"keptForReview", kept, "duplicatesRemoved", duplicates, "skipped", skipped, "anchored", anchored,
		"unlinked", len(r.Unlinked), "workflowsNotRun", r.WorkflowsNotRun, "paymentsLinked", r.PaymentsLinked)
}
