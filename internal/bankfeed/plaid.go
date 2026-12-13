// SPDX-License-Identifier: MIT

package bankfeed

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Plaid wire types (docs/BANK_FEED_PLAID.md). They mirror the JSON Plaid
// returns from /transactions/sync and /accounts/get, field for field, so the
// server can seal what it fetched without reshaping it and every device reads
// the same thing. Amounts stay json.Number: they are parsed straight to minor
// units, never through a float.

// Plaid account types this package reads.
const (
	PlaidTypeDepository = "depository"
	PlaidTypeCredit     = "credit"
	PlaidTypeLoan       = "loan"
	PlaidTypeInvestment = "investment"
	PlaidTypeOther      = "other"
)

// Plaid's transactions_update_status values.
const (
	// PlaidUpdateNotReady means Plaid has not prepared any transactions yet.
	PlaidUpdateNotReady = "NOT_READY"
	// PlaidUpdateInitialComplete means the last 30 days are ready.
	PlaidUpdateInitialComplete = "INITIAL_UPDATE_COMPLETE"
	// PlaidUpdateHistoricalComplete means the whole history asked for is ready.
	PlaidUpdateHistoricalComplete = "HISTORICAL_UPDATE_COMPLETE"
)

// PlaidBalances is an account's balances. Every figure is nullable in Plaid's
// answer, so each is a pointer: a missing balance must never read as zero.
type PlaidBalances struct {
	Current                *json.Number `json:"current,omitempty"`
	Available              *json.Number `json:"available,omitempty"`
	Limit                  *json.Number `json:"limit,omitempty"`
	ISOCurrencyCode        string       `json:"iso_currency_code,omitempty"`
	UnofficialCurrencyCode string       `json:"unofficial_currency_code,omitempty"`
}

// BankAccountSnapshot is one account as Plaid describes it, balances included.
//
// EnrollmentID is not Plaid's: it is the bank login (Plaid item_id) the
// account belongs to, which the server stamps on every account it seals, so a
// device can link the account without another lookup.
type BankAccountSnapshot struct {
	AccountID    string        `json:"account_id"`
	EnrollmentID string        `json:"enrollment_id,omitempty"`
	Name         string        `json:"name"`
	OfficialName string        `json:"official_name,omitempty"`
	Mask         string        `json:"mask,omitempty"`
	Type         string        `json:"type"`
	Subtype      string        `json:"subtype,omitempty"`
	Balances     PlaidBalances `json:"balances"`
}

// Currency is the account's currency code, upper case: Plaid's ISO code, or
// its unofficial code for currencies without one. Empty when Plaid gave none.
func (a BankAccountSnapshot) Currency() string {
	return currencyCode(a.Balances.ISOCurrencyCode, a.Balances.UnofficialCurrencyCode)
}

// IsCredit reports whether the account is a credit card or line of credit.
func (a BankAccountSnapshot) IsCredit() bool { return a.Type == PlaidTypeCredit }

// IsDebt reports whether the account's balance is an amount owed: a credit
// account or a loan.
func (a BankAccountSnapshot) IsDebt() bool {
	return a.Type == PlaidTypeCredit || a.Type == PlaidTypeLoan
}

// PlaidCategory is Plaid's personal_finance_category of a transaction.
type PlaidCategory struct {
	Primary  string `json:"primary"`
	Detailed string `json:"detailed,omitempty"`
}

// PlaidTransaction is one transaction in /transactions/sync's added or
// modified lists.
type PlaidTransaction struct {
	TransactionID string `json:"transaction_id"`
	AccountID     string `json:"account_id"`
	// Amount is positive when money leaves the account.
	Amount                 json.Number `json:"amount"`
	ISOCurrencyCode        string      `json:"iso_currency_code,omitempty"`
	UnofficialCurrencyCode string      `json:"unofficial_currency_code,omitempty"`
	// Date is the posted date, or the transaction date while pending
	// (YYYY-MM-DD).
	Date           string `json:"date"`
	AuthorizedDate string `json:"authorized_date,omitempty"`
	Name           string `json:"name"`
	MerchantName   string `json:"merchant_name,omitempty"`
	Pending        bool   `json:"pending"`
	// PendingTransactionID, on a posted transaction, names the pending one it
	// replaces; that pending id arrives in the same sync's removed list.
	PendingTransactionID    string         `json:"pending_transaction_id,omitempty"`
	PersonalFinanceCategory *PlaidCategory `json:"personal_finance_category,omitempty"`
}

// Currency is the transaction's currency code, upper case, or empty.
func (t PlaidTransaction) Currency() string {
	return currencyCode(t.ISOCurrencyCode, t.UnofficialCurrencyCode)
}

// Day parses the transaction's date as a UTC calendar day.
func (t PlaidTransaction) Day() (time.Time, error) { return parseDay(t.Date) }

// CategoryHint is Plaid's primary category ("FOOD_AND_DRINK"), or empty.
func (t PlaidTransaction) CategoryHint() string {
	if t.PersonalFinanceCategory == nil {
		return ""
	}
	return t.PersonalFinanceCategory.Primary
}

// RemovedTransaction is one entry of /transactions/sync's removed list.
type RemovedTransaction struct {
	TransactionID string `json:"transaction_id"`
	AccountID     string `json:"account_id,omitempty"`
}

// SyncPage is one /transactions/sync response.
type SyncPage struct {
	Added                    []PlaidTransaction    `json:"added"`
	Modified                 []PlaidTransaction    `json:"modified"`
	Removed                  []RemovedTransaction  `json:"removed"`
	NextCursor               string                `json:"next_cursor"`
	HasMore                  bool                  `json:"has_more"`
	Accounts                 []BankAccountSnapshot `json:"accounts"`
	TransactionsUpdateStatus string                `json:"transactions_update_status"`
}

// AccountsResponse is an /accounts/get response, reduced to what the feed uses.
type AccountsResponse struct {
	Accounts []BankAccountSnapshot `json:"accounts"`
	Item     struct {
		ItemID        string `json:"item_id"`
		InstitutionID string `json:"institution_id,omitempty"`
	} `json:"item"`
}

// DecodeSyncPage parses a /transactions/sync response body.
func DecodeSyncPage(body []byte) (SyncPage, error) {
	var out SyncPage
	if err := json.Unmarshal(body, &out); err != nil {
		return SyncPage{}, fmt.Errorf("bankfeed: decode plaid sync page: %w", err)
	}
	return out, nil
}

// DecodeAccountsResponse parses an /accounts/get response body.
func DecodeAccountsResponse(body []byte) (AccountsResponse, error) {
	var out AccountsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return AccountsResponse{}, fmt.Errorf("bankfeed: decode plaid accounts: %w", err)
	}
	return out, nil
}

func currencyCode(iso, unofficial string) string {
	if c := strings.TrimSpace(iso); c != "" {
		return strings.ToUpper(c)
	}
	return strings.ToUpper(strings.TrimSpace(unofficial))
}

func parseDay(s string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("bankfeed: date %q: %w", s, err)
	}
	return d, nil
}
