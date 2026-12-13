// SPDX-License-Identifier: MIT

package bankfeed

import (
	"sort"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/staging"
)

// MatchWindowDays is how far apart, in days, a bank row and a row already in the
// ledger may be dated and still be the same purchase. Banks post a few days after
// the purchase, and a row typed by hand or imported from a statement carries
// either date.
const MatchWindowDays = 3

// Update is an existing row rewritten by an inbox item.
type Update struct {
	Before, After domain.Transaction
	// Adopted is true when the row was already in the ledger (typed by hand or
	// imported from a file) and the bank row was recognised as the same purchase:
	// it keeps its id and gains the bank's id.
	Adopted bool
	// Detached is true when the bank removed the bank row a ledger row had
	// adopted: the row stays, as the person's own again.
	Detached bool
}

// Replace is a pending bank row the bank reissued under a new id when it
// posted, usually because Plaid's posted row names it as its
// pending_transaction_id. The old row is deleted and the new one added with
// everything the household had added to the old one (category, payee, note,
// tags, splits, members, attachments, review).
type Replace struct {
	Old domain.Transaction
	New Mapped
}

// Plan is what one inbox item changes on one account. Applying it is the caller's job,
// as one commit, so it syncs as ordinary record changes.
type Plan struct {
	// Add are bank rows the ledger does not have. They have no category yet.
	Add []Mapped
	// Update are rows whose bank-owned fields changed, rows adopted as bank rows,
	// and adopted rows released because the bank removed them.
	Update []Update
	// Replace are pending rows the bank reissued under a new id.
	Replace []Replace
	// Delete are bank rows the bank removed.
	Delete []domain.Transaction
	// Keep are bank rows the bank removed but someone has worked on (a note, a
	// split, an attachment). They stay, for a person to decide.
	Keep []domain.Transaction
	// Duplicates are rows deleted because another row already holds the same
	// bank transaction: two devices that imported before syncing can each have
	// written one.
	Duplicates []domain.Transaction
	// Unchanged counts rows in the item the ledger already had exactly.
	Unchanged int
}

// Empty reports whether the plan changes nothing.
func (p Plan) Empty() bool {
	return len(p.Add) == 0 && len(p.Update) == 0 && len(p.Replace) == 0 && len(p.Delete) == 0 &&
		len(p.Keep) == 0 && len(p.Duplicates) == 0
}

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

// collapseDuplicates keeps one row per bank transaction on acc and returns the
// rest. Two rows can share a bank id after a sync: one device adopted a row
// typed by hand while another, which had not seen that row yet, added the bank
// row. The adopted row wins, because it carries what the person typed; among
// rows of the same kind the smallest id wins, so every device picks the same.
// A duplicate someone has worked on is kept rather than deleted.
func collapseDuplicates(acc domain.Account, existing []domain.Transaction) (kept, duplicates []domain.Transaction) {
	groups := map[string][]domain.Transaction{}
	for _, t := range existing {
		if t.AccountID == acc.ID && t.ExternalID != "" {
			groups[t.ExternalID] = append(groups[t.ExternalID], t)
		}
	}
	drop := map[string]bool{}
	for _, rows := range groups {
		if len(rows) < 2 {
			continue
		}
		sort.SliceStable(rows, func(i, j int) bool { return survivesOver(rows[i], rows[j], acc) })
		for _, dup := range rows[1:] {
			if workedOn(dup) {
				continue
			}
			drop[dup.ID] = true
			duplicates = append(duplicates, dup)
		}
	}
	for _, t := range existing {
		if !drop[t.ID] {
			kept = append(kept, t)
		}
	}
	sortTransactions(duplicates)
	return kept, duplicates
}

// survivesOver reports whether a is kept over b when both hold the same bank
// transaction: an adopted row over one the feed wrote, then the smaller id.
func survivesOver(a, b domain.Transaction, acc domain.Account) bool {
	aa, ab := wasAdopted(a, acc), wasAdopted(b, acc)
	if aa != ab {
		return aa
	}
	return a.ID < b.ID
}

// wasAdopted reports whether a bank row is a ledger row that adopted the bank's
// id, rather than one the feed created: only the feed names rows by RecordID.
// An adopted row keeps its own Source, so the sign rules for how it was first
// written still apply to it.
func wasAdopted(t domain.Transaction, acc domain.Account) bool {
	return t.ExternalID != "" && t.ID != RecordID(acc.BankLink.Provider, t.ExternalID)
}

// followBank returns cur with the bank-owned fields taken from in. The payee is
// the household's once set, because people rename merchants.
func followBank(cur, in domain.Transaction) domain.Transaction {
	after := cur
	after.Amount = in.Amount
	after.Date = in.Date
	after.Desc = in.Desc
	after.Pending = in.Pending
	if after.Payee == "" {
		after.Payee = in.Payee
	}
	return after
}

func sameBankFields(a, b domain.Transaction) bool {
	return a.Amount == b.Amount && a.Date.Equal(b.Date) && a.Desc == b.Desc &&
		a.Pending == b.Pending && a.Payee == b.Payee && a.Source == b.Source
}

// match finds the closest-dated row among pool that is the same purchase as in:
// the same payee within MatchWindowDays and, when sameAmount, the same amount.
// Among rows at the same distance the earliest in pool wins, and pool is sorted,
// so the choice is the same on every device.
func match(in domain.Transaction, pool []domain.Transaction, taken map[string]bool, sameAmount bool) (domain.Transaction, bool) {
	names := []string{staging.Normalize(in.Payee), staging.Normalize(in.Desc)}
	var best domain.Transaction
	bestGap, found := MatchWindowDays+1, false
	for _, c := range pool {
		if taken[c.ID] || (sameAmount && c.Amount != in.Amount) || c.Amount.Currency != in.Amount.Currency {
			continue
		}
		gap := dayGap(c.Date, in.Date)
		if gap >= bestGap || !sameName(names, staging.Normalize(c.Payee), staging.Normalize(c.Desc)) {
			continue
		}
		best, bestGap, found = c, gap, true
	}
	return best, found
}

func sameName(names []string, others ...string) bool {
	for _, n := range names {
		for _, o := range others {
			if n != "" && n == o {
				return true
			}
		}
	}
	return false
}

// workedOn reports whether someone has added something of their own to t: a
// note, a split or an attachment. Tags and the reviewed mark do not count,
// because the household's rules and workflows set those on new rows by
// themselves; counting them would keep every rule-tagged pending row the bank
// drops, and leave two copies of a bank transaction after a sync.
func workedOn(t domain.Transaction) bool {
	return t.Note != "" || len(t.Splits) > 0 || len(t.Attachments) > 0
}

func dayGap(a, b time.Time) int {
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return int(d.Hours() / 24)
}

func sortTransactions(ts []domain.Transaction) {
	sort.SliceStable(ts, func(i, j int) bool {
		if !ts[i].Date.Equal(ts[j].Date) {
			return ts[i].Date.Before(ts[j].Date)
		}
		return ts[i].ID < ts[j].ID
	})
}

func sortedMapped(in []Mapped) []Mapped {
	out := append([]Mapped(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Transaction, out[j].Transaction
		if !a.Date.Equal(b.Date) {
			return a.Date.Before(b.Date)
		}
		return a.ExternalID < b.ExternalID
	})
	return out
}
