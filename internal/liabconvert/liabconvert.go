// SPDX-License-Identifier: MIT

// Package liabconvert moves a debt kept under the older positive-owed convention
// (the amount owed stored as a positive balance) to the negative-owed convention
// every new debt uses, where the amount owed is a negative balance and a charge
// is a negative amount for the balance and for budgets alike.
//
// Under the old convention the ledger mixes two signs. Rows the app booked
// against the account's convention (transfer legs, statement-import rows, bill
// payments, balance checkpoints and the opening balance) were written in the
// debt's own sign; Money out and Money in rows typed in the forms were written
// in cash-flow sign, so a charge paid the debt down. Converting flips the first
// kind and keeps the second, which is what makes a $50 charge on $6,000 owed
// read as $6,050 owed.
//
// A row whose sign cannot be told from how it was written (a CSV import, a
// transfer marked by hand, an older balance adjustment) holds the whole account:
// it is reported and nothing on that account changes. The conversion is
// deterministic, so two devices converting the same data write the same bytes.
package liabconvert

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// Hold names why an account cannot be converted automatically.
type Hold string

const (
	// HoldImported is a row imported from a file, whose sign is the file's.
	HoldImported Hold = "imported"
	// HoldHandTransfer is a row marked as a transfer by hand, kept in the sign it was typed in.
	HoldHandTransfer Hold = "hand-transfer"
	// HoldAssistant is a row the assistant wrote; some of those paths book the debt's sign and some do not.
	HoldAssistant Hold = "assistant"
	// HoldReconcileAdjustment is a statement-reconciliation adjustment, a remainder against cleared rows.
	HoldReconcileAdjustment Hold = "reconcile-adjustment"
	// HoldLegacyAdjustment is a balance adjustment written before balance checkpoints existed.
	HoldLegacyAdjustment Hold = "legacy-adjustment"
	// HoldCheckpoints is more than one balance checkpoint on the account.
	HoldCheckpoints Hold = "checkpoints"
	// HoldCheckpointTiming is a charge or deposit dated the same day as the account's last
	// balance update, which may or may not have been on the account when it was made.
	HoldCheckpointTiming Hold = "checkpoint-timing"
	// HoldOverflow is an amount whose opposite does not fit.
	HoldOverflow Hold = "overflow"
)

// HeldRow is one row that holds an account, with the reason.
type HeldRow struct {
	TransactionID string
	Reason        Hold
}

// Plan is the conversion of one account. When Held is empty, Account,
// Transactions and Snapshots are the records to write in place of the ones
// they share an ID with; otherwise nothing should be written.
type Plan struct {
	Account      domain.Account
	Transactions []domain.Transaction
	Snapshots    []domain.BalanceSnapshot
	// Flipped, Kept and Recomputed count the account's rows by what happened to them.
	Flipped, Kept, Recomputed int
	Held                      []HeldRow
}

// Needs reports whether account is a debt still kept under the positive-owed convention.
func Needs(account domain.Account) bool {
	return account.IsLiability() && account.WithLiabilitySign().LiabilitySign == domain.LiabilityPositiveOwed
}

// Convert plans the conversion of account, given every transaction and balance
// snapshot (other accounts' records are ignored). It returns an error when the
// account does not need converting.
func Convert(account domain.Account, txns []domain.Transaction, snapshots []domain.BalanceSnapshot) (Plan, error) {
	if !Needs(account) {
		return Plan{}, fmt.Errorf("liabconvert: account %q is not a positive-owed debt", account.ID)
	}
	var p Plan
	hold := func(id string, why Hold) { p.Held = append(p.Held, HeldRow{TransactionID: id, Reason: why}) }

	next := account
	next.LiabilitySign = domain.LiabilityNegativeOwed
	opening, ok := negate(account.OpeningBalance.Amount)
	if !ok {
		hold("", HoldOverflow)
	}
	next.OpeningBalance.Amount = opening
	p.Account = next

	rows := make([]domain.Transaction, 0)
	for _, t := range txns {
		if t.AccountID == account.ID {
			rows = append(rows, t)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	var checkpoints []domain.Transaction
	for _, t := range rows {
		switch kind, why := classify(t); kind {
		case booked:
			flipped, ok := flip(t)
			if !ok {
				hold(t.ID, HoldOverflow)
				continue
			}
			p.Transactions = append(p.Transactions, flipped)
			p.Flipped++
		case cashFlow:
			p.Kept++
		case checkpoint:
			checkpoints = append(checkpoints, t)
		default:
			hold(t.ID, why)
		}
	}
	switch len(checkpoints) {
	case 0:
	case 1:
		if id, unclear := timingUnclear(checkpoints[0], rows); unclear {
			hold(id, HoldCheckpointTiming)
			break
		}
		cp, ok := recompute(checkpoints[0], rows)
		if !ok {
			hold(checkpoints[0].ID, HoldOverflow)
			break
		}
		p.Transactions = append(p.Transactions, cp)
		p.Recomputed++
	default:
		for _, cp := range checkpoints {
			hold(cp.ID, HoldCheckpoints)
		}
	}

	for _, s := range snapshots {
		if s.AccountID != account.ID {
			continue
		}
		v, ok := negate(s.BalanceMinor)
		if !ok {
			hold("", HoldOverflow)
			continue
		}
		s.BalanceMinor = v
		p.Snapshots = append(p.Snapshots, s)
	}
	sort.Slice(p.Snapshots, func(i, j int) bool { return p.Snapshots[i].ID < p.Snapshots[j].ID })
	return p, nil
}

type rowKind int

const (
	held rowKind = iota
	booked
	cashFlow
	checkpoint
)

// classify tells how a row on a positive-owed debt was signed when it was written.
func classify(t domain.Transaction) (rowKind, Hold) {
	switch {
	case t.IsBalanceCheckpoint():
		return checkpoint, ""
	case strings.HasPrefix(t.ID, "reconcile-adjust-"):
		return held, HoldReconcileAdjustment
	case t.Source == domain.TxnSourceBankFeed:
		// A bank feed books each row in the account's own sign.
		return booked, ""
	case t.Source == domain.TxnSourceImported:
		// A CSV import carries the file's sign (and a document id, so this comes first).
		return held, HoldImported
	case t.IsTransfer() && appTransferGroup(t.TransferGroupID):
		// Both legs of a transfer the app made (a payment, a recurring transfer) are booked in
		// each account's own sign.
		return booked, ""
	case t.IsTransfer():
		// Marked or linked as a transfer by hand: the amount is whatever the row had.
		return held, HoldHandTransfer
	case t.Source == domain.TxnSourceScanned && t.SourceDocID != "":
		// A statement import books each row against the account's convention.
		return booked, ""
	case t.Payee != "" && t.Desc == "Bill payment: "+t.Payee:
		// Paying a bill on the debt books the payment in the debt's sign.
		return booked, ""
	case t.Desc == "Balance adjustment":
		return held, HoldLegacyAdjustment
	case t.Source == domain.TxnSourceAssistant:
		return held, HoldAssistant
	default:
		// Money out and Money in from the forms, receipts, goal contributions and recurring
		// occurrences are written in cash-flow sign, which is already the new convention's.
		return cashFlow, ""
	}
}

// appTransferGroup reports whether group is one the app gives the legs it writes itself:
// "transfer-group-<hash>" for a transfer between accounts and "transfer-<hash>-group" for a
// recurring one. Linking two existing rows as a transfer gives them some other group.
func appTransferGroup(group string) bool {
	return strings.HasPrefix(group, "transfer-group-") ||
		(strings.HasPrefix(group, "transfer-") && strings.HasSuffix(group, "-group"))
}

// flip returns t with its amount and every split's amount negated.
func flip(t domain.Transaction) (domain.Transaction, bool) {
	amount, ok := negate(t.Amount.Amount)
	if !ok {
		return t, false
	}
	t.Amount.Amount = amount
	if len(t.Splits) > 0 {
		splits := make([]domain.CategorySplit, len(t.Splits))
		for i, s := range t.Splits {
			v, ok := negate(s.Amount.Amount)
			if !ok {
				return t, false
			}
			s.Amount.Amount = v
			splits[i] = s
		}
		t.Splits = splits
	}
	return t, true
}

// timingUnclear reports a cash-flow row that cannot be placed before or after the balance
// update the checkpoint records. The update netted itself against every row on the account
// at that moment, and no row records when it was entered, so its date stands in: a row
// dated before the update's day was there, one dated after it came later, and one dated
// the update's own day could be either.
//
// Two cases still read wrong and cannot be seen: a row entered after the update but dated
// before its day, and a row already entered when a backdated update was made but dated
// after the update's as-of day. The account's BalanceAsOf cannot bound the second, because
// marking an account up to date moves it without a new checkpoint.
func timingUnclear(cp domain.Transaction, rows []domain.Transaction) (string, bool) {
	on := day(cp.Date)
	for _, t := range rows {
		if t.ID == cp.ID {
			continue
		}
		if kind, _ := classify(t); kind == cashFlow && day(t.Date) == on {
			return t.ID, true
		}
	}
	return "", false
}

func day(t time.Time) string { return t.Format(time.DateOnly) }

// recompute keeps what a balance checkpoint said. The checkpoint closed the gap between the
// rows then on the account and the balance the user stated, so after the conversion it still
// has to land on that balance. The stated balance is the same figure in both conventions'
// display, and under the new one it is also the stored balance; the rows it sat on top of are
// taken as those dated before its day (timingUnclear holds any dated that day). Flipping the
// opening and the booked rows negates their part of the gap, while the cash-flow rows keep their sign, so the checkpoint becomes
// -old - 2×(cash-flow rows up to it).
func recompute(cp domain.Transaction, rows []domain.Transaction) (domain.Transaction, bool) {
	var cash int64
	for _, t := range rows {
		if t.ID == cp.ID || day(t.Date) >= day(cp.Date) {
			continue
		}
		if kind, _ := classify(t); kind != cashFlow {
			continue
		}
		var ok bool
		if cash, ok = add(cash, t.Amount.Amount); !ok {
			return cp, false
		}
	}
	neg, ok := negate(cp.Amount.Amount)
	if !ok {
		return cp, false
	}
	twice, ok := add(cash, cash)
	if !ok {
		return cp, false
	}
	amount, ok := add(neg, -twice)
	if !ok || twice == math.MinInt64 {
		return cp, false
	}
	cp.Amount.Amount = amount
	return cp, true
}

func negate(v int64) (int64, bool) {
	if v == math.MinInt64 {
		return 0, false
	}
	return -v, true
}

func add(a, b int64) (int64, bool) {
	s := a + b
	if (b > 0 && s < a) || (b < 0 && s > a) {
		return 0, false
	}
	return s, true
}
