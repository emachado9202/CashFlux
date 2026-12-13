// SPDX-License-Identifier: MIT

package bankfeed

import (
	"errors"
	"fmt"
	"strings"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// ErrWrongAccount is returned when a transaction is mapped onto an account it
// does not belong to.
var ErrWrongAccount = errors.New("bankfeed: transaction belongs to another bank account")

// Sign convention.
//
// Teller reports a transaction's amount as a signed decimal string and does not
// document which way the sign points. This package reads it in cash-flow sign
// from the account holder's side, for every account type: negative is money
// leaving (a purchase, a withdrawal), positive is money arriving (a deposit, a
// refund, a card payment received). A credit balance is read as the amount owed,
// positive. Both readings are checked against Teller's sandbox before the feed
// is turned on (docs/TELLER_BANK_FEED.md, build step 1); if Teller points the
// other way for credit accounts, creditSign below is the one place to change.
const creditSign int64 = 1

// RecordID is the CashFlux id of the row that holds a bank transaction. It is
// derived from the provider's id alone, so two devices importing the same
// purchase before they sync write the same record, and the per-record sync
// merge sees one row instead of two.
func RecordID(provider domain.BankProvider, externalID string) string {
	return "bank-" + string(provider) + "-" + externalID
}

// CashFlowMinor parses a Teller amount into minor units of currencyCode, in
// cash-flow sign (negative is money out). It never goes through a float.
func CashFlowMinor(amount string, isCredit bool, currencyCode string) (int64, error) {
	minor, err := money.ParseMinor(amount, currency.Decimals(currencyCode))
	if err != nil {
		return 0, fmt.Errorf("bankfeed: amount %q: %w", amount, err)
	}
	if isCredit {
		minor *= creditSign
	}
	return minor, nil
}

// Mapped is one bank transaction ready for the ledger, plus what the bank
// suggests about it.
type Mapped struct {
	Transaction domain.Transaction
	// CategoryHint is the bank's own category ("groceries", "dining"), used only
	// when none of the household's rules categorize the row. Empty when unknown.
	CategoryHint string
}

// MapTransaction turns a Teller transaction into the row CashFlux stores for it
// on acc. The amount is booked in acc's own sign, so a purchase on a card kept
// as a negative balance is negative and on an older card kept positive it is
// positive. Only bank-owned fields are set; categorization is the importer's.
func MapTransaction(tt TellerTransaction, acc domain.Account, isCredit bool) (Mapped, error) {
	if !acc.IsLinked() || acc.BankLink.ExternalAccountID != tt.AccountID {
		return Mapped{}, ErrWrongAccount
	}
	day, err := tt.Day()
	if err != nil {
		return Mapped{}, err
	}
	cashFlow, err := CashFlowMinor(tt.Amount, isCredit, acc.Currency)
	if err != nil {
		return Mapped{}, err
	}
	desc := strings.TrimSpace(tt.Description)
	payee := strings.TrimSpace(tt.Details.Counterparty.Name)
	if payee == "" {
		payee = desc
	}
	return Mapped{
		Transaction: domain.Transaction{
			ID:         RecordID(acc.BankLink.Provider, tt.ID),
			AccountID:  acc.ID,
			Date:       day,
			Payee:      payee,
			Desc:       desc,
			Amount:     money.New(cashFlow*acc.InflowSign(), acc.Currency),
			Source:     domain.TxnSourceBankFeed,
			ExternalID: tt.ID,
			Pending:    tt.IsPending(),
		},
		CategoryHint: tt.Details.Category,
	}, nil
}

// BankBalanceMinor is the balance Teller reports for an account, booked in acc's
// own sign: what an asset holds, or what a debt owes under acc's convention.
// It prefers the ledger balance and falls back to the available balance.
func BankBalanceMinor(b TellerBalance, acc domain.Account, isCredit bool) (int64, error) {
	figure := b.Ledger
	if figure == nil || strings.TrimSpace(*figure) == "" {
		figure = b.Available
	}
	if figure == nil || strings.TrimSpace(*figure) == "" {
		return 0, fmt.Errorf("bankfeed: account %s has no balance", b.AccountID)
	}
	minor, err := money.ParseMinor(*figure, currency.Decimals(acc.Currency))
	if err != nil {
		return 0, fmt.Errorf("bankfeed: balance %q: %w", *figure, err)
	}
	if isCredit {
		// Read as the amount owed; in stated terms a debt is negative.
		minor = -minor * creditSign
	}
	return minor * acc.InflowSign(), nil
}
