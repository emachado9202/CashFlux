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
// Teller reports amounts as signed decimal strings and does not document which
// way the sign points, for transactions or balances. This table is the one
// place that says how they are read; each entry is 1 or -1 and turns Teller's
// figure into cash-flow sign (negative is money leaving the household) or, for
// a credit balance, into the amount owed. The values are checked against
// Teller's sandbox before the feed is turned on (docs/TELLER_BANK_FEED.md,
// build step 1).
var tellerSigns = struct {
	// DepositoryTxn and CreditTxn read a transaction's amount on a bank
	// account and on a credit account.
	DepositoryTxn, CreditTxn int64
	// CreditBalanceOwed reads a credit account's balance as the amount owed.
	CreditBalanceOwed int64
}{DepositoryTxn: 1, CreditTxn: 1, CreditBalanceOwed: 1}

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
		return minor * tellerSigns.CreditTxn, nil
	}
	return minor * tellerSigns.DepositoryTxn, nil
}

// Mapped is one bank transaction ready for the ledger, plus what the bank
// suggests about it.
type Mapped struct {
	Transaction domain.Transaction
	// CategoryHint is the bank's own category ("groceries", "dining"), used only
	// when none of the household's rules categorize the row. Empty when unknown.
	CategoryHint string
	// ReplacesPending, on a posted row, is the bank's id of the pending row it
	// replaces (Plaid's pending_transaction_id). Empty otherwise.
	ReplacesPending string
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
		minor = -minor * tellerSigns.CreditBalanceOwed
	}
	return minor * acc.InflowSign(), nil
}
