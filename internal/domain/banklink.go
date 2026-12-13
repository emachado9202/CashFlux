// SPDX-License-Identifier: MIT

package domain

import "time"

// BankProvider names the service that feeds an account's transactions from the
// bank (docs/TELLER_BANK_FEED.md).
type BankProvider string

// Bank providers.
const (
	// BankProviderTeller is Teller (teller.io).
	BankProviderTeller BankProvider = "teller"
	// BankProviderPlaid is Plaid (plaid.com).
	BankProviderPlaid BankProvider = "plaid"
)

// Valid reports whether p is a known bank provider.
func (p BankProvider) Valid() bool { return p == BankProviderTeller || p == BankProviderPlaid }

// BankLink ties a CashFlux account to one account at the bank, as the provider
// identifies it.
//
// It holds only facts that never change after linking, because the account
// record syncs between devices: a field that every device rewrote (a "last
// imported" time, a connection status) would make two devices edit the same
// record and raise a conflict on every import. Connection status and freshness
// come from the server, which owns the connection.
type BankLink struct {
	// Provider is the service that feeds this account.
	Provider BankProvider `json:"provider"`
	// EnrollmentID is the provider's id for the bank login this account belongs
	// to; one login can hold several accounts.
	EnrollmentID string `json:"enrollmentId"`
	// ExternalAccountID is the provider's id for the account itself.
	ExternalAccountID string `json:"externalAccountId"`
	// LinkedAt is when the account was linked.
	LinkedAt time.Time `json:"linkedAt"`
}

// IsLinked reports whether a is fed from the bank.
func (a Account) IsLinked() bool {
	return a.BankLink != nil && a.BankLink.ExternalAccountID != ""
}

// IsFromBank reports whether t is fed from the bank: written by a bank feed, or
// a row typed by hand or imported from a file that a bank row was recognised as.
func (t Transaction) IsFromBank() bool { return t.ExternalID != "" }
