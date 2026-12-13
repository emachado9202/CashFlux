// SPDX-License-Identifier: MIT

// Package bankfeed turns what the bank-feed provider, Plaid, returns into
// CashFlux records and decides how each inbox item changes the ledger
// (docs/BANK_FEED_PLAID.md). It is pure: no network, no storage, no
// syscall/js. The server fetches and seals; the client opens items and calls this package to import them.
package bankfeed
