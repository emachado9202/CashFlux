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

// Fetch is one fetch of one bank account.
type Fetch struct {
	// Account is the linked CashFlux account.
	Account domain.Account
	// Incoming are the fetched rows, already mapped with MapTransaction.
	Incoming []Mapped
	// From and To bound the days the fetch covered, inclusive. A pending bank row
	// dated inside them that the bank no longer returns has been dropped by the
	// bank. A zero From means the fetch was the account's full history.
	From, To time.Time
}

// Update is an existing row rewritten by the fetch.
type Update struct {
	Before, After domain.Transaction
	// Adopted is true when the row was already in the ledger (typed by hand or
	// imported from a file) and the bank row was recognised as the same purchase:
	// it keeps its id and gains the bank's id.
	Adopted bool
	// Detached is true when the bank dropped the pending row a ledger row had
	// adopted: the row stays, as the person's own again.
	Detached bool
}

// Replace is a pending bank row the bank reissued under a new id when it
// posted. The old row is deleted and the new one added with everything the
// household had added to the old one (category, payee, note, tags, members).
type Replace struct {
	Old domain.Transaction
	New Mapped
}

// Plan is what one fetch changes in the ledger. Applying it is the caller's job,
// as one commit, so it syncs as ordinary record changes.
type Plan struct {
	// Add are bank rows the ledger does not have. They have no category yet.
	Add []Mapped
	// Update are rows whose bank-owned fields changed, rows adopted as bank rows,
	// and adopted rows released because the bank dropped them.
	Update []Update
	// Replace are pending rows the bank reissued under a new id.
	Replace []Replace
	// Delete are pending bank rows the bank dropped.
	Delete []domain.Transaction
	// Keep are pending bank rows the bank dropped but someone has worked on (a
	// note, tags, a split, an attachment, a review). They stay, for a person to
	// decide.
	Keep []domain.Transaction
	// Duplicates are rows deleted because another row already holds the same
	// bank transaction: two devices that imported before syncing can each have
	// written one.
	Duplicates []domain.Transaction
	// Unchanged counts fetched rows the ledger already had exactly.
	Unchanged int
}

// Empty reports whether the plan changes nothing.
func (p Plan) Empty() bool {
	return len(p.Add) == 0 && len(p.Update) == 0 && len(p.Replace) == 0 && len(p.Delete) == 0 &&
		len(p.Keep) == 0 && len(p.Duplicates) == 0
}

// Reconcile decides what a fetch changes, given the account's rows already in
// the ledger. It is deterministic: the same fetch and ledger give the same plan
// on every device, which keeps two devices that import the same fetch from
// writing different records.
//
// Each fetched row is matched, in order:
//  1. by the bank's id, to the bank row already holding it. Its bank-owned
//     fields (amount, date, description, pending) follow the bank; the
//     household's own edits (category, payee, note, tags, splits) are kept.
//  2. to a pending row the bank dropped in this fetch, with the same payee and a
//     date within MatchWindowDays: the bank reissued it under a new id when it
//     posted, often with a new amount (a tip). The household's edits carry over.
//  3. by content, to one row the bank did not write (same amount and payee, a
//     date within MatchWindowDays). It keeps its id, its source and the
//     household's edits, gains the bank's id, and from then on follows the bank
//     like any bank row, so history imported from a file or typed by hand is
//     not counted twice.
//  4. otherwise it is added.
//
// Any other pending row inside the fetched days that the bank no longer returns
// is deleted, or kept for review when someone has worked on it. A dropped row
// that had adopted a ledger row releases it instead.
func Reconcile(f Fetch, existing []domain.Transaction) Plan {
	var plan Plan
	if !f.Account.IsLinked() {
		return plan
	}
	existing, plan.Duplicates = collapseDuplicates(f.Account, existing)
	incoming := sortedMapped(f.Incoming)
	fetched := map[string]bool{}
	for _, m := range incoming {
		fetched[m.Transaction.ExternalID] = true
	}

	byExternal := map[string]domain.Transaction{}
	var candidates, dropped []domain.Transaction
	for _, t := range existing {
		if t.AccountID != f.Account.ID {
			continue
		}
		switch {
		case t.ExternalID == "":
			if !t.IsBalanceCheckpoint() {
				candidates = append(candidates, t)
			}
		case !fetched[t.ExternalID] && t.Pending && covers(f, t.Date):
			dropped = append(dropped, t)
		default:
			if cur, ok := byExternal[t.ExternalID]; !ok || survivesOver(t, cur, f.Account) {
				byExternal[t.ExternalID] = t
			}
		}
	}
	sortTransactions(candidates)
	sortTransactions(dropped)

	seen := map[string]bool{}
	taken := map[string]bool{}
	for _, m := range incoming {
		in := m.Transaction
		if seen[in.ExternalID] {
			continue
		}
		seen[in.ExternalID] = true
		if cur, ok := byExternal[in.ExternalID]; ok {
			after := followBank(cur, in)
			if sameBankFields(cur, after) {
				plan.Unchanged++
				continue
			}
			plan.Update = append(plan.Update, Update{Before: cur, After: after})
			continue
		}
		if old, ok := match(in, dropped, taken, false); ok {
			taken[old.ID] = true
			after := followBank(old, in)
			after.ExternalID = in.ExternalID
			if !wasAdopted(old, f.Account) {
				after.ID = in.ID
				plan.Replace = append(plan.Replace, Replace{Old: old, New: Mapped{Transaction: after, CategoryHint: m.CategoryHint}})
				continue
			}
			plan.Update = append(plan.Update, Update{Before: old, After: after, Adopted: true})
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

	for _, cur := range dropped {
		switch {
		case taken[cur.ID]:
		case wasAdopted(cur, f.Account):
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

func covers(f Fetch, day time.Time) bool {
	if !f.To.IsZero() && day.After(f.To) {
		return false
	}
	return f.From.IsZero() || !day.Before(f.From)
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
