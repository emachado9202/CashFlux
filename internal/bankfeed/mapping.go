// SPDX-License-Identifier: MIT

package bankfeed

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// ErrWrongAccount is returned when a transaction is mapped onto an account it
// does not belong to.
var ErrWrongAccount = errors.New("bankfeed: transaction belongs to another bank account")

// ErrCurrencyMismatch is returned for a transaction in another currency than
// the account it is mapped onto.
var ErrCurrencyMismatch = errors.New("bankfeed: transaction is in another currency than its account")

// Plaid sign convention.
//
// This table is the one place that says how Plaid's figures are read. Each
// entry is 1 or -1. Transaction entries turn Plaid's amount into cash-flow
// sign (negative is money leaving the household); balance entries turn a debt
// account's current balance into the amount owed.
var plaidSigns = struct {
	// DepositoryTxn: documented by Plaid. A positive amount is money moving
	// out of the account, so a purchase is negative in CashFlux.
	DepositoryTxn int64
	// CreditTxn: confirmed in Plaid's sandbox on 2026-12-13. Card purchases
	// arrive positive (145 of 145), the same "positive is money out" rule.
	CreditTxn int64
	// LoanTxn: Plaid's rule, not yet seen in practice: the sandbox sends no
	// transactions for loans, only their balances.
	LoanTxn int64
	// OtherTxn covers investment and other accounts, under the same rule.
	OtherTxn int64
	// CreditBalanceOwed: documented by Plaid. A positive current balance on a
	// credit account is the amount owed.
	CreditBalanceOwed int64
	// LoanBalanceOwed: documented by Plaid. A loan's current balance is the
	// principal still owed, positive.
	LoanBalanceOwed int64
}{DepositoryTxn: -1, CreditTxn: -1, LoanTxn: -1, OtherTxn: -1, CreditBalanceOwed: 1, LoanBalanceOwed: 1}

// RecordID is the CashFlux id of the row that holds a bank transaction. It is
// derived from the provider's id alone, so two devices importing the same
// purchase before they sync write the same record, and the per-record sync
// merge sees one row instead of two.
func RecordID(provider domain.BankProvider, externalID string) string {
	return "bank-" + string(provider) + "-" + externalID
}

// Mapped is one bank transaction ready for the ledger, plus what the bank
// suggests about it.
type Mapped struct {
	Transaction domain.Transaction
	// CategoryHint is Plaid's primary category code ("FOOD_AND_DRINK"), used
	// only when none of the household's rules categorize the row
	// (CategoryForPlaidHint). Empty when unknown.
	CategoryHint string
	// ReplacesPending, on a posted row, is the bank's id of the pending row it
	// replaces (Plaid's pending_transaction_id). Empty otherwise.
	ReplacesPending string
}

// plaidTxnSign is the table's transaction entry for an account type.
func plaidTxnSign(accountType string) int64 {
	switch accountType {
	case PlaidTypeDepository:
		return plaidSigns.DepositoryTxn
	case PlaidTypeCredit:
		return plaidSigns.CreditTxn
	case PlaidTypeLoan:
		return plaidSigns.LoanTxn
	default:
		return plaidSigns.OtherTxn
	}
}

// parseMinor parses a Plaid amount into minor units of currencyCode without a
// float. Plaid sends JSON numbers; zeros past the currency's decimals ("12.50"
// for a whole-cent currency, "3.100" for cents) are accepted, any other extra
// digit is an error rather than a rounding.
func parseMinor(amount json.Number, currencyCode string) (int64, error) {
	s := strings.TrimSpace(amount.String())
	decimals := currency.Decimals(currencyCode)
	if i := strings.IndexByte(s, '.'); i >= 0 {
		frac := s[i+1:]
		for len(frac) > decimals && strings.HasSuffix(frac, "0") {
			frac = frac[:len(frac)-1]
		}
		s = s[:i+1] + frac
		s = strings.TrimSuffix(s, ".")
	}
	minor, err := money.ParseMinor(s, decimals)
	if err != nil {
		return 0, fmt.Errorf("bankfeed: amount %q: %w", amount, err)
	}
	if minor == math.MinInt64 {
		return 0, fmt.Errorf("bankfeed: amount %q is out of range", amount)
	}
	return minor, nil
}

// PlaidCashFlowMinor parses a Plaid transaction amount into minor units of
// currencyCode, in cash-flow sign (negative is money out), for an account of
// Plaid's accountType. The sign is applied after parsing, never to the text.
func PlaidCashFlowMinor(amount json.Number, accountType, currencyCode string) (int64, error) {
	minor, err := parseMinor(amount, currencyCode)
	if err != nil {
		return 0, err
	}
	return minor * plaidTxnSign(accountType), nil
}

// MapPlaidTransaction turns a Plaid transaction into the row CashFlux stores
// for it on acc, an account of Plaid's accountType. The amount is booked in
// acc's own sign, so a purchase on a card kept as a negative balance is
// negative and on an older card kept positive it is positive. Only bank-owned
// fields are set; categorization is the importer's.
func MapPlaidTransaction(pt PlaidTransaction, acc domain.Account, accountType string) (Mapped, error) {
	if !acc.IsLinked() || acc.BankLink.ExternalAccountID != pt.AccountID || pt.TransactionID == "" {
		return Mapped{}, ErrWrongAccount
	}
	if cur := pt.Currency(); cur != "" && acc.Currency != "" && !strings.EqualFold(cur, acc.Currency) {
		return Mapped{}, ErrCurrencyMismatch
	}
	d, err := pt.Day()
	if err != nil {
		return Mapped{}, err
	}
	cashFlow, err := PlaidCashFlowMinor(pt.Amount, accountType, acc.Currency)
	if err != nil {
		return Mapped{}, err
	}
	desc := strings.TrimSpace(pt.Name)
	payee := strings.TrimSpace(pt.MerchantName)
	if payee == "" {
		payee = desc
	}
	return Mapped{
		Transaction: domain.Transaction{
			ID:         RecordID(acc.BankLink.Provider, pt.TransactionID),
			AccountID:  acc.ID,
			Date:       d,
			Payee:      payee,
			Desc:       desc,
			Amount:     money.New(cashFlow*acc.InflowSign(), acc.Currency),
			Source:     domain.TxnSourceBankFeed,
			ExternalID: pt.TransactionID,
			Pending:    pt.Pending,
		},
		CategoryHint:    pt.CategoryHint(),
		ReplacesPending: strings.TrimSpace(pt.PendingTransactionID),
	}, nil
}

// PlaidBalanceMinor is the balance Plaid reports for an account, booked in
// acc's own sign: what an asset holds, or what a debt owes under acc's
// convention. It prefers the current balance and falls back to the available
// balance.
func PlaidBalanceMinor(a BankAccountSnapshot, acc domain.Account) (int64, error) {
	figure := a.Balances.Current
	if figure == nil || strings.TrimSpace(figure.String()) == "" {
		figure = a.Balances.Available
	}
	if figure == nil || strings.TrimSpace(figure.String()) == "" {
		return 0, fmt.Errorf("bankfeed: account %s has no balance", a.AccountID)
	}
	minor, err := parseMinor(*figure, acc.Currency)
	if err != nil {
		return 0, fmt.Errorf("bankfeed: balance: %w", err)
	}
	switch a.Type {
	case PlaidTypeCredit:
		// Read as the amount owed; in stated terms a debt is negative.
		minor = -minor * plaidSigns.CreditBalanceOwed
	case PlaidTypeLoan:
		minor = -minor * plaidSigns.LoanBalanceOwed
	}
	return minor * acc.InflowSign(), nil
}
