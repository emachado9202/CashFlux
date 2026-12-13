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
	// Skipped counts rows the bank sent that could not be read (a bad amount or
	// date); they are left out rather than guessed.
	Skipped int
}

// PayloadPlan is what one inbox item changes across the household's accounts.
type PayloadPlan struct {
	Accounts []AccountPlan
	// Unlinked are bank accounts no CashFlux account is linked to yet.
	Unlinked []TellerAccount
	// Closed are bank accounts the bank reports closed. Nothing is changed for
	// them: an empty fetch must not read as every pending row being dropped.
	Closed []TellerAccount
}

// PlanPayload decides what an inbox item changes, account by account. Only
// accounts linked to a bank account in the item are touched; closed bank
// accounts and ones nobody has linked are reported and left alone.
func PlanPayload(p InboxPayload, accounts []domain.Account, existing []domain.Transaction) PayloadPlan {
	linked := map[string]domain.Account{}
	for _, a := range accounts {
		if a.IsLinked() && !a.Archived {
			linked[a.BankLink.ExternalAccountID] = a
		}
	}
	var out PayloadPlan
	for _, af := range p.Accounts {
		if af.Closed {
			out.Closed = append(out.Closed, af.Account)
			continue
		}
		acc, ok := linked[af.Account.ID]
		if !ok {
			out.Unlinked = append(out.Unlinked, af.Account)
			continue
		}
		ap := AccountPlan{Account: acc}
		var incoming []Mapped
		for _, tt := range af.Transactions {
			m, err := MapTransaction(tt, acc, af.Account.IsCredit())
			if err != nil {
				ap.Skipped++
				continue
			}
			incoming = append(incoming, m)
		}
		ap.Plan = Reconcile(Fetch{Account: acc, Incoming: incoming, From: p.From, To: p.To}, existing)
		if af.Balance != nil {
			if bal, err := BankBalanceMinor(*af.Balance, acc, af.Account.IsCredit()); err == nil {
				ap.BankBalance, ap.HasBalance = bal, true
			}
		}
		out.Accounts = append(out.Accounts, ap)
	}
	sort.SliceStable(out.Accounts, func(i, j int) bool { return out.Accounts[i].Account.ID < out.Accounts[j].Account.ID })
	return out
}
