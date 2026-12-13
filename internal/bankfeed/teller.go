// SPDX-License-Identifier: MIT

// Package bankfeed turns what a bank-feed provider returns into CashFlux
// records and decides how each fetch changes the ledger
// (docs/TELLER_BANK_FEED.md). It is pure: no network, no storage, no
// syscall/js. The server fetches; the client calls this package to import.
package bankfeed

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// TellerInstitution is the bank an account belongs to, as Teller names it.
type TellerInstitution struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// TellerAccount is one account in Teller's GET /accounts response.
type TellerAccount struct {
	ID           string            `json:"id"`
	EnrollmentID string            `json:"enrollment_id"`
	Name         string            `json:"name"`
	Type         string            `json:"type"`    // "depository" or "credit"
	Subtype      string            `json:"subtype"` // "checking", "savings", "credit_card", …
	Currency     string            `json:"currency"`
	LastFour     string            `json:"last_four"`
	Status       string            `json:"status"` // "open" or "closed"
	Institution  TellerInstitution `json:"institution"`
}

// IsCredit reports whether the account is a credit account (a card or line).
func (a TellerAccount) IsCredit() bool { return a.Type == "credit" }

// TellerCounterparty is the other side of a transaction, when Teller knows it.
type TellerCounterparty struct {
	Name string `json:"name"`
	Type string `json:"type"` // "organization" or "person"
}

// TellerDetails is Teller's enrichment of a transaction.
type TellerDetails struct {
	ProcessingStatus string             `json:"processing_status"`
	Category         string             `json:"category"`
	Counterparty     TellerCounterparty `json:"counterparty"`
}

// TellerTransaction is one transaction in Teller's
// GET /accounts/:id/transactions response.
type TellerTransaction struct {
	ID          string        `json:"id"`
	AccountID   string        `json:"account_id"`
	Amount      string        `json:"amount"` // signed decimal string
	Date        string        `json:"date"`   // YYYY-MM-DD
	Description string        `json:"description"`
	Status      string        `json:"status"` // "posted" or "pending"
	Type        string        `json:"type"`
	Details     TellerDetails `json:"details"`
}

// IsPending reports whether the bank has not posted the transaction yet.
func (t TellerTransaction) IsPending() bool { return t.Status == "pending" }

// Day parses the transaction's date as a UTC calendar day.
func (t TellerTransaction) Day() (time.Time, error) {
	return parseDay(t.Date)
}

// TellerBalance is Teller's GET /accounts/:id/balances response. Either figure
// may be absent, but Teller always provides at least one.
type TellerBalance struct {
	AccountID string  `json:"account_id"`
	Ledger    *string `json:"ledger"`
	Available *string `json:"available"`
}

// DecodeAccounts parses a GET /accounts response body.
func DecodeAccounts(body []byte) ([]TellerAccount, error) {
	var out []TellerAccount
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("bankfeed: decode teller accounts: %w", err)
	}
	return out, nil
}

// DecodeTransactions parses a GET /accounts/:id/transactions response body.
func DecodeTransactions(body []byte) ([]TellerTransaction, error) {
	var out []TellerTransaction
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("bankfeed: decode teller transactions: %w", err)
	}
	return out, nil
}

// DecodeBalance parses a GET /accounts/:id/balances response body.
func DecodeBalance(body []byte) (TellerBalance, error) {
	var out TellerBalance
	if err := json.Unmarshal(body, &out); err != nil {
		return TellerBalance{}, fmt.Errorf("bankfeed: decode teller balance: %w", err)
	}
	return out, nil
}

func parseDay(s string) (time.Time, error) {
	d, err := time.Parse(time.DateOnly, strings.TrimSpace(s))
	if err != nil {
		return time.Time{}, fmt.Errorf("bankfeed: date %q: %w", s, err)
	}
	return d, nil
}
