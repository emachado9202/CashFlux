// SPDX-License-Identifier: MIT

package syncengine

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/store"
)

// addOldCard writes a card kept under the positive-owed convention, with a charge
// typed as Money out and a payment leg the app booked in the card's own sign.
func addOldCard(db *store.SQLiteStore) error {
	if err := db.PutAccount(domain.Account{ID: "card", Name: "Visa", Class: domain.ClassLiability, Type: domain.TypeCreditCard,
		Currency: "USD", OpeningBalance: money.New(600000, "USD"), LiabilitySign: domain.LiabilityPositiveOwed}); err != nil {
		return err
	}
	when := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	if err := db.PutTransaction(domain.Transaction{ID: "gas", AccountID: "card", Amount: money.New(-5000, "USD"), Date: when, Desc: "Gas"}); err != nil {
		return err
	}
	return db.PutTransaction(domain.Transaction{ID: "transfer-pay-in", AccountID: "card", Amount: money.New(-20000, "USD"), Date: when,
		Desc: "Payment", TransferAccountID: "acc-1", TransferGroupID: "transfer-group-pay"})
}

func convertDebts(t *testing.T, d *testDevice) {
	t.Helper()
	d.edit(func(db *store.SQLiteStore) error {
		report, err := appstate.ConvertPositiveOwedDebtsIn(db)
		if err == nil && len(report.Converted) != 1 {
			t.Fatalf("%s converted %+v", d.name, report)
		}
		return err
	})
}

func cardRecord(t *testing.T, d *testDevice) (domain.Account, int64) {
	t.Helper()
	card, _, err := d.local.db.GetAccount("card")
	if err != nil {
		t.Fatal(err)
	}
	pay, _, err := d.local.db.GetTransaction("transfer-pay-in")
	if err != nil {
		t.Fatal(err)
	}
	return card, pay.Amount.Amount
}

// Two devices that both convert the same card on their own write the same bytes,
// so the sync merges them with nothing held.
func TestBothDevicesConvertingADebtMergeWithoutConflict(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(addOldCard)
	a.sync()
	b.sync()
	convertDebts(t, a)
	convertDebts(t, b)
	a.sync()
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	if len(a.held())+len(b.held()) != 0 {
		t.Fatalf("held: A %+v, B %+v", a.held(), b.held())
	}
	card, pay := cardRecord(t, a)
	if card.LiabilitySign != domain.LiabilityNegativeOwed || card.OpeningBalance.Amount != -600000 || pay != 20000 {
		t.Fatalf("card = %q %d, payment %d; want converted once", card.LiabilitySign, card.OpeningBalance.Amount, pay)
	}
}

// A device that has not converted yet and adds a charge offline keeps it: the charge
// merges into the converted card as more debt, and nothing is flipped twice.
func TestAStaleDeviceChargeMergesIntoAConvertedDebt(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(addOldCard)
	a.sync()
	b.sync()
	convertDebts(t, a)
	a.sync()
	b.edit(func(db *store.SQLiteStore) error {
		return db.PutTransaction(domain.Transaction{ID: "coffee", AccountID: "card", Amount: money.New(-500, "USD"),
			Date: time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC), Desc: "Coffee"})
	})
	b.sync()
	a.sync()
	assertConverged(t, a, b)
	if len(a.held())+len(b.held()) != 0 {
		t.Fatalf("held: A %+v, B %+v", a.held(), b.held())
	}
	card, pay := cardRecord(t, b)
	if card.LiabilitySign != domain.LiabilityNegativeOwed || pay != 20000 {
		t.Fatalf("card = %q, payment %d", card.LiabilitySign, pay)
	}
	coffee, _, _ := b.local.db.GetTransaction("coffee")
	if coffee.Amount.Amount != -500 {
		t.Fatalf("the stale device's charge became %d", coffee.Amount.Amount)
	}
	again, err := appstate.ConvertPositiveOwedDebtsIn(b.local.db)
	if err != nil || len(again.Converted)+len(again.Held) != 0 {
		t.Fatalf("a later run = %+v, %v; want nothing to do", again, err)
	}
}

// At start the conversion runs before sync can queue anything, so the app marks the
// dataset untracked and the next sync finds the converted records by comparing with
// the base copy. They reach the other device like any edit.
func TestADebtConvertedBeforeSyncStartsReachesTheOtherDevice(t *testing.T) {
	_, a, b := twoDevices(t)
	a.edit(addOldCard)
	a.sync()
	b.sync()
	if _, err := appstate.ConvertPositiveOwedDebtsIn(a.local.db); err != nil {
		t.Fatal(err)
	}
	if err := a.engine.MarkUntracked(); err != nil {
		t.Fatal(err)
	}
	a.sync()
	b.sync()
	assertConverged(t, a, b)
	if len(a.held())+len(b.held()) != 0 {
		t.Fatalf("held: A %+v, B %+v", a.held(), b.held())
	}
	card, pay := cardRecord(t, b)
	if card.LiabilitySign != domain.LiabilityNegativeOwed || card.OpeningBalance.Amount != -600000 || pay != 20000 {
		t.Fatalf("the other device has card %q %d, payment %d", card.LiabilitySign, card.OpeningBalance.Amount, pay)
	}
}
