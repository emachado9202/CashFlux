// SPDX-License-Identifier: MIT

package bankfeed

import (
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// Changes is what one inbox item says about one linked account: Plaid's
// change stream, already mapped.
type Changes struct {
	// Account is the linked CashFlux account.
	Account domain.Account
	// Upserts are the item's added and modified rows on the account, mapped
	// with MapPlaidTransaction. Both mean "the bank holds this row now"; the
	// ledger may or may not have it yet.
	Upserts []Mapped
	// Removed are the bank's ids of rows the bank removed from the account.
	Removed []string
	// Full is true when the item is the bank's whole current history (a sync
	// from an empty cursor) rather than the changes since the last item.
	Full bool
}

// PlanChanges decides what one item changes on one account, given the rows
// already in the ledger. It is deterministic: the same item and ledger give
// the same plan on every device, and applying an item twice changes nothing
// the second time.
//
// Each upserted row is matched, in order:
//  1. by the bank's id, to the bank row already holding it. Its bank-owned
//     fields (amount, date, description, pending) follow the bank; the
//     household's own edits (category, payee, note, tags, splits, members,
//     attachments, reviewed) are kept.
//  2. when it is a posted row naming the pending row it replaces
//     (ReplacesPending), to that pending row; these links are settled before
//     any other row is matched. The posted row takes over with
//     everything the household added. The new record id is the posted
//     row's, unless the pending row was a ledger row that had adopted the
//     bank's id, which keeps its own.
//  3. to a pending row the bank removed in this item, with the same payee and
//     a date within MatchWindowDays, for banks that do not link the two.
//  4. by content, to one row the bank did not write (same amount and payee, a
//     date within MatchWindowDays, not a balance checkpoint). It keeps its
//     id, its source and the household's edits and gains the bank's id, so
//     history imported from a file or typed by hand is not counted twice.
//  5. otherwise it is added.
//
// A removed row is deleted, or kept for review when someone has worked on it
// (a note, a split, an attachment). A removed row that had adopted a ledger
// row releases it instead. A removed id the ledger never had changes nothing.
//
// A Full item also removes every bank row on the account that it does not
// hold, but only rows dated on or after the oldest row it holds for the
// account: Plaid prepares a login's history in stages and keeps a limited
// window, so a short or empty full set must never read as older rows gone.
func PlanChanges(c Changes, existing []domain.Transaction) Plan {
	var plan Plan
	if !c.Account.IsLinked() {
		return plan
	}
	acc := c.Account
	existing, plan.Duplicates = collapseDuplicates(acc, existing)

	upserts := latestByExternalID(c.Upserts)
	held := map[string]bool{}
	for _, m := range upserts {
		held[m.Transaction.ExternalID] = true
	}

	byExternal := map[string]domain.Transaction{}
	var candidates []domain.Transaction
	for _, t := range existing {
		if t.AccountID != acc.ID {
			continue
		}
		if t.ExternalID == "" {
			if !t.IsBalanceCheckpoint() {
				candidates = append(candidates, t)
			}
			continue
		}
		if cur, ok := byExternal[t.ExternalID]; !ok || survivesOver(t, cur, acc) {
			byExternal[t.ExternalID] = t
		}
	}
	sortTransactions(candidates)

	removed := map[string]bool{}
	for _, id := range c.Removed {
		if !held[id] {
			removed[id] = true
		}
	}
	if c.Full {
		if oldest, ok := oldestDate(upserts); ok {
			for ext, t := range byExternal {
				if !held[ext] && !t.Date.Before(oldest) {
					removed[ext] = true
				}
			}
		}
	}
	var gone, gonePending []domain.Transaction
	for ext := range removed {
		if t, ok := byExternal[ext]; ok {
			gone = append(gone, t)
			if t.Pending {
				gonePending = append(gonePending, t)
			}
		}
	}
	sortTransactions(gone)
	sortTransactions(gonePending)

	// Explicit pending links go first, so a guess for another row can never
	// take a pending row the bank says a posted row replaces.
	taken := map[string]bool{}
	done := map[string]bool{}
	for _, m := range upserts {
		if _, ok := byExternal[m.Transaction.ExternalID]; ok {
			continue
		}
		if old, ok := replacedPending(m, byExternal, held, taken); ok {
			plan.takeOver(old, m, acc, taken)
			done[m.Transaction.ExternalID] = true
		}
	}
	for _, m := range upserts {
		in := m.Transaction
		if done[in.ExternalID] {
			continue
		}
		if cur, ok := byExternal[in.ExternalID]; ok {
			after := followBank(cur, in)
			if sameBankFields(cur, after) {
				plan.Unchanged++
				continue
			}
			plan.Update = append(plan.Update, Update{Before: cur, After: after})
			continue
		}
		if old, ok := match(in, gonePending, taken, false); ok {
			plan.takeOver(old, m, acc, taken)
			continue
		}
		if cur, ok := match(in, candidates, taken, true); ok {
			taken[cur.ID] = true
			after := followBank(cur, in)
			after.ExternalID = in.ExternalID
			plan.Update = append(plan.Update, Update{Before: cur, After: after, Adopted: true})
			continue
		}
		plan.Add = append(plan.Add, m)
	}

	for _, cur := range gone {
		switch {
		case taken[cur.ID]:
		case wasAdopted(cur, acc):
			after := cur
			after.ExternalID, after.Pending = "", false
			plan.Update = append(plan.Update, Update{Before: cur, After: after, Detached: true})
		case workedOn(cur):
			plan.Keep = append(plan.Keep, cur)
		default:
			plan.Delete = append(plan.Delete, cur)
		}
	}
	return plan
}

// replacedPending finds the pending row m names as the one it replaces, when
// the ledger holds it, the bank no longer does, and nothing took it yet.
func replacedPending(m Mapped, byExternal map[string]domain.Transaction, held, taken map[string]bool) (domain.Transaction, bool) {
	if m.ReplacesPending == "" || held[m.ReplacesPending] {
		return domain.Transaction{}, false
	}
	old, ok := byExternal[m.ReplacesPending]
	if !ok || taken[old.ID] {
		return domain.Transaction{}, false
	}
	return old, true
}

// takeOver records the posted row m taking over the pending row old, with
// everything the household added to it.
func (p *Plan) takeOver(old domain.Transaction, m Mapped, acc domain.Account, taken map[string]bool) {
	taken[old.ID] = true
	in := m.Transaction
	after := followBank(old, in)
	after.ExternalID = in.ExternalID
	if wasAdopted(old, acc) {
		p.Update = append(p.Update, Update{Before: old, After: after, Adopted: true})
		return
	}
	after.ID = in.ID
	p.Replace = append(p.Replace, Replace{Old: old, New: Mapped{Transaction: after, CategoryHint: m.CategoryHint}})
}

// latestByExternalID keeps the last word on each bank id (a modification
// listed after the addition) and sorts the result by date, then id.
func latestByExternalID(in []Mapped) []Mapped {
	last := map[string]int{}
	for i, m := range in {
		last[m.Transaction.ExternalID] = i
	}
	out := make([]Mapped, 0, len(last))
	for i, m := range in {
		if last[m.Transaction.ExternalID] == i {
			out = append(out, m)
		}
	}
	return sortedMapped(out)
}

func oldestDate(ms []Mapped) (time.Time, bool) {
	if len(ms) == 0 {
		return time.Time{}, false
	}
	oldest := ms[0].Transaction.Date
	for _, m := range ms[1:] {
		if m.Transaction.Date.Before(oldest) {
			oldest = m.Transaction.Date
		}
	}
	return oldest, true
}
