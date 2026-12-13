// SPDX-License-Identifier: MIT

package appstate

import (
	"errors"
	"testing"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
)

func TestLinkingRefusesABankAccountAlreadyLinked(t *testing.T) {
	a := bankApp(t)
	if err := a.PutAccount(domain.Account{ID: "sav", Name: "Savings", OwnerID: "m1", Scope: domain.ScopeIndividual,
		Class: domain.ClassAsset, Type: domain.TypeSavings, Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		link domain.BankLink
		want error
	}{
		{"taken by checking", bankChecking, ErrBankAccountLinked},
		{"no bank account", domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "enr_1"}, ErrBankLinkInvalid},
		{"unknown provider", domain.BankLink{Provider: "mx", EnrollmentID: "enr_1", ExternalAccountID: "acc_sav"}, ErrBankLinkInvalid},
		{"free", domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "enr_1", ExternalAccountID: "acc_sav"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if err := a.LinkBankAccount("sav", c.link); !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
		})
	}
	sav, _, _ := a.Store().GetAccount("sav")
	if !sav.IsLinked() || sav.BankLink.LinkedAt.IsZero() {
		t.Fatalf("savings link = %+v", sav.BankLink)
	}
	if err := a.LinkBankAccount("chk", bankChecking); err != nil {
		t.Fatalf("relinking an account to its own bank account: %v", err)
	}
	if err := a.UnlinkBankAccount("sav"); err != nil {
		t.Fatal(err)
	}
	if sav, _, _ = a.Store().GetAccount("sav"); sav.IsLinked() {
		t.Fatal("unlink kept the link")
	}
}

func TestCreateAccountFromBank(t *testing.T) {
	cases := []struct {
		name      string
		acct      bankfeed.BankAccountSnapshot
		wantType  domain.AccountType
		wantClass domain.AccountClass
		wantErr   error
	}{
		{"checking", bankfeed.BankAccountSnapshot{AccountID: "acc_1", Name: "Everyday", Type: "depository", Subtype: "checking", Mask: "1234", Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "usd"}},
			domain.TypeChecking, domain.ClassAsset, nil},
		{"savings", bankfeed.BankAccountSnapshot{AccountID: "acc_2", Name: "Rainy day", Type: "depository", Subtype: "savings", Mask: "5678", Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}},
			domain.TypeSavings, domain.ClassAsset, nil},
		{"credit card", bankfeed.BankAccountSnapshot{AccountID: "acc_3", Name: "Rewards card", Type: "credit", Subtype: "credit card", Mask: "9012", Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}},
			domain.TypeCreditCard, domain.ClassLiability, nil},
		{"unknown kind", bankfeed.BankAccountSnapshot{AccountID: "acc_4", Name: "Brokerage", Type: "investment", Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}},
			"", "", ErrBankAccountType},
		{"already linked", bankfeed.BankAccountSnapshot{AccountID: "acc_chk", Name: "Again", Type: "depository", Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}},
			"", "", ErrBankAccountLinked},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := bankApp(t)
			ac, err := a.CreateAccountFromBank(c.acct, "enr_9", "Chase", "m1")
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("err = %v, want %v", err, c.wantErr)
			}
			if err != nil {
				return
			}
			stored, ok, _ := a.Store().GetAccount(ac.ID)
			if !ok || stored.Type != c.wantType || stored.Class != c.wantClass || stored.Mask != c.acct.Mask ||
				stored.Institution != "Chase" || stored.Currency != "USD" || stored.Name != c.acct.Name {
				t.Fatalf("account = %+v", stored)
			}
			if !stored.IsLinked() || stored.BankLink.EnrollmentID != "enr_9" || stored.BankLink.ExternalAccountID != c.acct.AccountID {
				t.Fatalf("link = %+v", stored.BankLink)
			}
			if stored.IsLiability() && stored.LiabilitySign != domain.LiabilityNegativeOwed {
				t.Fatalf("a new debt is kept as %q, want negative_owed", stored.LiabilitySign)
			}
		})
	}
}
