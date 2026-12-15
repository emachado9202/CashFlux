// SPDX-License-Identifier: MIT

package appstate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/id"
	"github.com/monstercameron/CashFlux/internal/money"
)

// ErrBankAccountLinked is returned when a bank account is already linked to
// another CashFlux account: its transactions can feed only one.
var ErrBankAccountLinked = errors.New("this bank account is already linked to another account")

// ErrBankLinkInvalid is returned for a link that names no provider, bank login
// or bank account.
var ErrBankLinkInvalid = errors.New("the bank link is incomplete")

// ErrBankAccountType is returned for a bank account CashFlux cannot hold yet.
var ErrBankAccountType = errors.New("this kind of bank account is not supported yet")

// ErrBankInvestmentAccount is returned for an investment account at the bank:
// its holdings and trades are not transactions the feed can follow. It
// matches ErrBankAccountType with errors.Is.
var ErrBankInvestmentAccount = fmt.Errorf("investment accounts can't be followed from the bank yet: %w", ErrBankAccountType)

// LinkBankAccount links an existing account to an account at the bank, so the
// bank's transactions feed it. It refuses a bank account another account is
// already linked to. LinkedAt is set to now when the link has none.
func (a *App) LinkBankAccount(accountID string, link domain.BankLink) error {
	if err := a.roleGuard(); err != nil {
		return err
	}
	if !link.Provider.Valid() || strings.TrimSpace(link.EnrollmentID) == "" || strings.TrimSpace(link.ExternalAccountID) == "" {
		return ErrBankLinkInvalid
	}
	ac, ok, err := a.store.GetAccount(accountID)
	if err != nil {
		return fmt.Errorf("appstate: link bank account: read %q: %w", accountID, err)
	}
	if !ok {
		return fmt.Errorf("appstate: link bank account: account %q not found", accountID)
	}
	if err := a.checkBankAccountFree(accountID, link.ExternalAccountID); err != nil {
		return err
	}
	if link.LinkedAt.IsZero() {
		link.LinkedAt = a.clock().UTC()
	}
	ac.BankLink = &link
	if err := a.PutAccount(ac); err != nil {
		return fmt.Errorf("appstate: link bank account %q: %w", accountID, err)
	}
	a.log.Info("account linked to the bank", "accountId", accountID, "enrollment", link.EnrollmentID)
	return nil
}

// UnlinkBankAccount stops the bank feeding an account. The transactions it
// already brought stay.
func (a *App) UnlinkBankAccount(accountID string) error {
	if err := a.roleGuard(); err != nil {
		return err
	}
	ac, ok, err := a.store.GetAccount(accountID)
	if err != nil {
		return fmt.Errorf("appstate: unlink bank account: read %q: %w", accountID, err)
	}
	if !ok {
		return fmt.Errorf("appstate: unlink bank account: account %q not found", accountID)
	}
	if ac.BankLink == nil {
		return nil
	}
	ac.BankLink = nil
	if err := a.putAccount(ac, true); err != nil {
		return fmt.Errorf("appstate: unlink bank account %q: %w", accountID, err)
	}
	a.log.Info("account unlinked from the bank", "accountId", accountID)
	return nil
}

// CreateAccountFromBank creates an account for a bank account and links it
// (BankAccountType says which kind). A credit card or loan is kept as a
// negative balance (domain.Account.WithOwedOpening). The opening balance
// starts at zero; the first import anchors it to the bank's balance.
func (a *App) CreateAccountFromBank(acct bankfeed.BankAccountSnapshot, enrollmentID, institution, ownerMemberID string) (domain.Account, error) {
	if err := a.roleGuard(); err != nil {
		return domain.Account{}, err
	}
	typ, err := BankAccountType(acct)
	if err != nil {
		return domain.Account{}, err
	}
	if strings.TrimSpace(enrollmentID) == "" {
		enrollmentID = acct.EnrollmentID
	}
	link := domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: strings.TrimSpace(enrollmentID),
		ExternalAccountID: strings.TrimSpace(acct.AccountID), LinkedAt: a.clock().UTC()}
	if link.EnrollmentID == "" || link.ExternalAccountID == "" {
		return domain.Account{}, ErrBankLinkInvalid
	}
	if err := a.checkBankAccountFree("", link.ExternalAccountID); err != nil {
		return domain.Account{}, err
	}
	cur := acct.Currency()
	scope := domain.ScopeIndividual
	if ownerMemberID == domain.GroupOwnerID {
		scope = domain.ScopeShared
	}
	ac := domain.Account{
		ID:             id.New(),
		Name:           bankAccountName(acct, institution),
		OwnerID:        ownerMemberID,
		Scope:          scope,
		Class:          typ.Class(),
		Type:           typ,
		Institution:    strings.TrimSpace(institution),
		Mask:           strings.TrimSpace(acct.Mask),
		BankLink:       &link,
		Currency:       cur,
		OpeningBalance: money.New(0, cur),
	}.WithOwedOpening()
	if err := a.PutAccount(ac); err != nil {
		return domain.Account{}, fmt.Errorf("appstate: create account from bank: %w", err)
	}
	a.log.Info("account created from the bank", "accountId", ac.ID, "type", string(typ))
	return ac, nil
}

// checkBankAccountFree refuses a bank account already linked to an account
// other than accountID.
func (a *App) checkBankAccountFree(accountID, externalAccountID string) error {
	accounts, err := a.store.ListAccounts()
	if err != nil {
		return fmt.Errorf("appstate: read accounts: %w", err)
	}
	for _, other := range accounts {
		if other.ID != accountID && other.IsLinked() && other.BankLink.ExternalAccountID == externalAccountID {
			return ErrBankAccountLinked
		}
	}
	return nil
}

// BankAccountType is the kind of account CashFlux keeps for a bank account:
//   - depository: savings, money market and CD accounts are savings accounts,
//     every other one a checking account;
//   - credit: a credit card;
//   - loan, by Plaid's subtype: a mortgage or home equity loan is a mortgage, a
//     line of credit (home equity, commercial or overdraft) a line of credit, a
//     consumer loan a personal loan, and any other loan (auto, student,
//     business, buy now pay later …) a loan.
//
// An investment account is refused with ErrBankInvestmentAccount and any other
// type with ErrBankAccountType.
func BankAccountType(acct bankfeed.BankAccountSnapshot) (domain.AccountType, error) {
	subtype := strings.ToLower(strings.TrimSpace(acct.Subtype))
	switch acct.Type {
	case bankfeed.PlaidTypeCredit:
		return domain.TypeCreditCard, nil
	case bankfeed.PlaidTypeDepository:
		switch subtype {
		case "savings", "money market", "cd":
			return domain.TypeSavings, nil
		default:
			return domain.TypeChecking, nil
		}
	case bankfeed.PlaidTypeLoan:
		switch subtype {
		case "mortgage", "home equity loan":
			return domain.TypeMortgage, nil
		case "home equity", "line of credit", "commercial line of credit", "overdraft":
			return domain.TypeLineOfCredit, nil
		case "consumer":
			return domain.TypePersonalLoan, nil
		default:
			return domain.TypeLoan, nil
		}
	case bankfeed.PlaidTypeInvestment:
		return "", ErrBankInvestmentAccount
	default:
		return "", ErrBankAccountType
	}
}

func bankAccountName(acct bankfeed.BankAccountSnapshot, institution string) string {
	if name := strings.TrimSpace(acct.Name); name != "" {
		return name
	}
	name := strings.TrimSpace(institution)
	if name == "" {
		name = "Bank account"
	}
	if last := strings.TrimSpace(acct.Mask); last != "" {
		name += " ••" + last
	}
	return name
}
