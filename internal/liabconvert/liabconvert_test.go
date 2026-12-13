// SPDX-License-Identifier: MIT

package liabconvert

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

var oldCard = domain.Account{ID: "card", Class: domain.ClassLiability, Type: domain.TypeCreditCard, Currency: "USD",
	OpeningBalance: money.New(600000, "USD"), LiabilitySign: domain.LiabilityPositiveOwed}

func row(id string, amount int64, edit func(*domain.Transaction)) domain.Transaction {
	t := domain.Transaction{ID: id, AccountID: "card", Amount: money.New(amount, "USD"), Date: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)}
	if edit != nil {
		edit(&t)
	}
	return t
}

func TestNeeds(t *testing.T) {
	negative := oldCard
	negative.LiabilitySign, negative.OpeningBalance.Amount = domain.LiabilityNegativeOwed, -600000
	unsigned := oldCard
	unsigned.LiabilitySign = ""
	asset := domain.Account{ID: "chk", Class: domain.ClassAsset, Type: domain.TypeChecking, OpeningBalance: money.New(5, "USD")}
	for _, tc := range []struct {
		name string
		a    domain.Account
		want bool
	}{
		{"a positive-owed card", oldCard, true},
		{"an unsigned card with a positive opening", unsigned, true},
		{"a negative-owed card", negative, false},
		{"an asset", asset, false},
	} {
		if got := Needs(tc.a); got != tc.want {
			t.Errorf("%s: Needs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestConvertSortsEachRowByHowItWasWritten(t *testing.T) {
	for _, tc := range []struct {
		name    string
		row     domain.Transaction
		flipped bool
		hold    Hold
	}{
		{"a Money out from the forms keeps its sign", row("gas", -5000, nil), false, ""},
		{"a Money in from the forms keeps its sign", row("refund", 1000, nil), false, ""},
		{"a receipt keeps its sign", row("rcpt", -2500, func(t *domain.Transaction) { t.Source = domain.TxnSourceScanned }), false, ""},
		{"a recurring charge keeps its sign", row("sub", -1500, func(t *domain.Transaction) { t.Source = domain.TxnSourceRecurring }), false, ""},
		{"an app transfer leg flips", row("transfer-ab-in", -20000, func(t *domain.Transaction) {
			t.TransferAccountID, t.TransferGroupID = "chk", "transfer-group-ab"
		}), true, ""},
		{"a recurring transfer leg flips", row("transfer-cd-in", -20000, func(t *domain.Transaction) {
			t.TransferAccountID, t.TransferGroupID, t.Source = "chk", "transfer-cd-group", domain.TxnSourceRecurring
		}), true, ""},
		{"a statement import row flips", row("stmt", 4000, func(t *domain.Transaction) {
			t.Source, t.SourceDocID = domain.TxnSourceScanned, "doc-1"
		}), true, ""},
		{"a bank-feed row flips", row("bank", 4000, func(t *domain.Transaction) {
			t.Source, t.ExternalID = domain.TxnSourceBankFeed, "txn_1"
		}), true, ""},
		{"a CSV row from Documents holds", row("csvdoc", -1200, func(t *domain.Transaction) {
			t.Source, t.SourceDocID = domain.TxnSourceImported, "doc-2"
		}), false, HoldImported},
		{"two rows linked as a transfer hold", row("linked", -1200, func(t *domain.Transaction) {
			t.TransferAccountID, t.TransferGroupID = "chk", "legacy-transfer-v1-abc"
		}), false, HoldHandTransfer},
		{"a bill payment flips", row("bill", -9000, func(t *domain.Transaction) { t.Payee, t.Desc = "Visa", "Bill payment: Visa" }), true, ""},
		{"a CSV import holds", row("csv", -1200, func(t *domain.Transaction) { t.Source = domain.TxnSourceImported }), false, HoldImported},
		{"a hand-marked transfer holds", row("hand", -1200, func(t *domain.Transaction) { t.TransferAccountID = "chk" }), false, HoldHandTransfer},
		{"an assistant row holds", row("ai", -1200, func(t *domain.Transaction) { t.Source = domain.TxnSourceAssistant }), false, HoldAssistant},
		{"a reconciliation adjustment holds", row("reconcile-adjust-ff", 300, nil), false, HoldReconcileAdjustment},
		{"an older balance adjustment holds", row("adj", 300, func(t *domain.Transaction) { t.Desc = "Balance adjustment" }), false, HoldLegacyAdjustment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := Convert(oldCard, []domain.Transaction{tc.row}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.hold != "" {
				if len(p.Held) != 1 || p.Held[0] != (HeldRow{TransactionID: tc.row.ID, Reason: tc.hold}) {
					t.Fatalf("held = %+v, want %s on %s", p.Held, tc.hold, tc.row.ID)
				}
				return
			}
			if len(p.Held) != 0 {
				t.Fatalf("held = %+v", p.Held)
			}
			if tc.flipped {
				if p.Flipped != 1 || len(p.Transactions) != 1 || p.Transactions[0].Amount.Amount != -tc.row.Amount.Amount {
					t.Fatalf("plan = %+v, want the row flipped", p)
				}
				return
			}
			if p.Kept != 1 || len(p.Transactions) != 0 {
				t.Fatalf("plan = %+v, want the row kept", p)
			}
		})
	}
}

func TestConvertFlipsTheOpeningSplitsAndSnapshots(t *testing.T) {
	leg := row("transfer-ab-in", -20000, func(t *domain.Transaction) {
		t.TransferAccountID, t.TransferGroupID = "chk", "transfer-group-ab"
		t.Splits = []domain.CategorySplit{{CategoryID: "a", Amount: money.New(-15000, "USD")}, {CategoryID: "b", Amount: money.New(-5000, "USD")}}
	})
	other := domain.BalanceSnapshot{ID: "s2", AccountID: "chk", BalanceMinor: 7}
	p, err := Convert(oldCard, []domain.Transaction{leg}, []domain.BalanceSnapshot{{ID: "s1", AccountID: "card", BalanceMinor: 600000}, other})
	if err != nil {
		t.Fatal(err)
	}
	if p.Account.OpeningBalance.Amount != -600000 || p.Account.LiabilitySign != domain.LiabilityNegativeOwed {
		t.Fatalf("account = %+v", p.Account)
	}
	if s := p.Transactions[0].Splits; s[0].Amount.Amount != 15000 || s[1].Amount.Amount != 5000 {
		t.Fatalf("splits = %+v, want each flipped", s)
	}
	if leg.Splits[0].Amount.Amount != -15000 {
		t.Fatal("the input's splits were changed in place")
	}
	if len(p.Snapshots) != 1 || p.Snapshots[0].ID != "s1" || p.Snapshots[0].BalanceMinor != -600000 {
		t.Fatalf("snapshots = %+v, want only the card's, flipped", p.Snapshots)
	}
}

// A balance update still lands on the balance the user stated: the checkpoint
// absorbs the cash-flow rows before it, which keep their sign.
func TestConvertRecomputesTheCheckpoint(t *testing.T) {
	at := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	gas := row("gas", -5000, nil)
	// Old: 6000 + (-50) + K = 5000 stored (stated -5000), so K = -950.
	cp := row("cp", -95000, func(t *domain.Transaction) { t.Date, t.BalanceCheckpointAt = at, at })
	later := row("later", -3000, func(t *domain.Transaction) { t.Date = at.AddDate(0, 0, 1) })
	p, err := Convert(oldCard, []domain.Transaction{gas, cp, later}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Recomputed != 1 || len(p.Transactions) != 1 {
		t.Fatalf("plan = %+v", p)
	}
	// New: -6000 + (-50) + K' = -5000, so K' = 1050.
	if got := p.Transactions[0].Amount.Amount; got != 105000 {
		t.Fatalf("checkpoint = %d, want 105000", got)
	}
	// A charge dated the update's own day may have come before or after it: held.
	sameDay := row("coffee", -400, func(t *domain.Transaction) { t.Date = at })
	if p, _ := Convert(oldCard, []domain.Transaction{gas, cp, sameDay}, nil); len(p.Held) != 1 ||
		p.Held[0] != (HeldRow{TransactionID: "coffee", Reason: HoldCheckpointTiming}) {
		t.Fatalf("same-day charge: held = %+v", p.Held)
	}
	two := cp
	two.ID = "cp2"
	if p, _ := Convert(oldCard, []domain.Transaction{cp, two}, nil); len(p.Held) != 2 || p.Held[0].Reason != HoldCheckpoints {
		t.Fatalf("two checkpoints: held = %+v", p.Held)
	}
}

func TestConvertIsDeterministic(t *testing.T) {
	rows := []domain.Transaction{
		row("b", -100, func(t *domain.Transaction) { t.TransferAccountID, t.TransferGroupID = "x", "transfer-group-1" }),
		row("a", -200, func(t *domain.Transaction) { t.Source, t.SourceDocID = domain.TxnSourceScanned, "d" }),
		row("c", -300, nil),
	}
	first, _ := Convert(oldCard, rows, nil)
	reversed := []domain.Transaction{rows[2], rows[1], rows[0]}
	second, _ := Convert(oldCard, reversed, nil)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("order of input changed the plan:\n%+v\n%+v", first, second)
	}
}

func TestConvertRefusesWhatItCannotConvert(t *testing.T) {
	negative := oldCard
	negative.LiabilitySign = domain.LiabilityNegativeOwed
	if _, err := Convert(negative, nil, nil); err == nil {
		t.Fatal("a negative-owed card was accepted")
	}
	huge := row("huge", math.MinInt64, func(t *domain.Transaction) { t.Source, t.SourceDocID = domain.TxnSourceScanned, "d" })
	if p, _ := Convert(oldCard, []domain.Transaction{huge}, nil); len(p.Held) != 1 || p.Held[0].Reason != HoldOverflow {
		t.Fatalf("held = %+v, want an overflow hold", p.Held)
	}
}
