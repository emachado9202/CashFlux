// SPDX-License-Identifier: MIT

package bankfeed

import (
	"sort"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// AccountPlan is what one inbox item changes for one linked account.
type AccountPlan struct {
	Account domain.Account
	Plan    Plan
	// BankBalance is the bank's balance booked in the account's sign, when
	// HasBalance is true.
	BankBalance int64
	HasBalance  bool
	// Skipped counts rows the bank sent that could not be read (a bad amount,
	// date or currency); they are left out rather than guessed.
	Skipped int
}

// PayloadPlan is what one inbox item changes across the household's accounts.
type PayloadPlan struct {
	Accounts []AccountPlan
	// Unlinked are bank accounts in the item no CashFlux account is linked to
	// yet, each stamped with the item's bank login.
	Unlinked []BankAccountSnapshot
}

// PlanPayload decides what an inbox item changes, account by account, with
// PlanChanges. Only accounts linked to a bank account the item mentions are
// touched, and a Full item's "absent means removed" rule applies only to
// accounts the item lists; bank accounts nobody has linked are reported and
// left alone. Items of one login must be planned and applied in Seq order.
func PlanPayload(p InboxPayload, accounts []domain.Account, existing []domain.Transaction) PayloadPlan {
	linked := map[string]domain.Account{}
	for _, a := range accounts {
		if a.IsLinked() && !a.Archived {
			linked[a.BankLink.ExternalAccountID] = a
		}
	}
	snapshots := map[string]BankAccountSnapshot{}
	mentioned := map[string]bool{}
	for _, s := range p.Accounts {
		snapshots[s.AccountID] = s
		mentioned[s.AccountID] = true
	}
	upserts := map[string][]PlaidTransaction{}
	for _, t := range append(append([]PlaidTransaction{}, p.Added...), p.Modified...) {
		upserts[t.AccountID] = append(upserts[t.AccountID], t)
		mentioned[t.AccountID] = true
	}
	removed := map[string][]string{}
	var removedAnywhere []string
	for _, r := range p.Removed {
		if r.AccountID == "" {
			removedAnywhere = append(removedAnywhere, r.TransactionID)
			continue
		}
		removed[r.AccountID] = append(removed[r.AccountID], r.TransactionID)
		mentioned[r.AccountID] = true
	}

	var out PayloadPlan
	for id := range mentioned {
		snap, listed := snapshots[id]
		acc, ok := linked[id]
		if !ok {
			if listed {
				if snap.EnrollmentID == "" {
					snap.EnrollmentID = p.EnrollmentID
				}
				out.Unlinked = append(out.Unlinked, snap)
			}
			continue
		}
		accountType := snap.Type
		if !listed {
			accountType = typeForAccount(acc)
		}
		ap := AccountPlan{Account: acc}
		c := Changes{Account: acc, Full: p.Full && listed, Removed: append(append([]string{}, removed[id]...), removedAnywhere...)}
		for _, pt := range upserts[id] {
			m, err := MapPlaidTransaction(pt, acc, accountType)
			if err != nil {
				ap.Skipped++
				continue
			}
			c.Upserts = append(c.Upserts, m)
		}
		ap.Plan = PlanChanges(c, existing)
		if listed {
			if bal, err := PlaidBalanceMinor(snap, acc); err == nil {
				ap.BankBalance, ap.HasBalance = bal, true
			}
		}
		out.Accounts = append(out.Accounts, ap)
	}
	sort.SliceStable(out.Accounts, func(i, j int) bool { return out.Accounts[i].Account.ID < out.Accounts[j].Account.ID })
	sort.SliceStable(out.Unlinked, func(i, j int) bool { return out.Unlinked[i].AccountID < out.Unlinked[j].AccountID })
	return out
}

// typeForAccount is the Plaid account type to read a linked account's rows
// as when the item does not describe the bank account: a loan or mortgage as a
// loan, any other debt as credit.
func typeForAccount(acc domain.Account) string {
	switch {
	case acc.IsInstallment():
		return PlaidTypeLoan
	case acc.Class == domain.ClassLiability:
		return PlaidTypeCredit
	default:
		return PlaidTypeDepository
	}
}
