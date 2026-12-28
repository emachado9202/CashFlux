// SPDX-License-Identifier: MIT

package budgeting

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// What was paid of a bill is not reserved again, and the rest stays reserved.
func TestBillPaidInPartReservesTheRest(t *testing.T) {
	part := func(day int, minor int64) domain.Transaction {
		p := purchase(dayIn(time.December, day), minor)
		p.Desc = "Loan payment"
		return p
	}
	transfer := func(day int, minor int64) domain.Transaction {
		return loanTransfer(dayIn(time.December, day), minor)
	}
	tagged := transfer(6, 45000)
	tagged.Desc, tagged.CategoryID = "ONLINE PMT 0012", "cat"
	unnamed := tagged
	unnamed.CategoryID = ""
	elsewhere := part(6, 45000)
	elsewhere.AccountID = "card"
	for _, tt := range []struct {
		name                  string
		txns                  []domain.Transaction
		autopay               bool
		reserved, spent, free int64
	}{
		{"half as spending", []domain.Transaction{part(6, 45000)}, false, 45000, 45000, 10000},
		{"half by transfer", []domain.Transaction{transfer(6, 45000)}, false, 45000, 45000, 10000},
		{"half by transfer to the debt, with the category", []domain.Transaction{tagged}, false, 45000, 45000, 10000},
		{"both halves", []domain.Transaction{part(6, 45000), transfer(12, 45000)}, false, 0, 90000, 10000},
		{"three parts", []domain.Transaction{transfer(4, 30000), transfer(6, 30000), transfer(12, 30000)}, false, 0, 90000, 10000},
		{"a purchase that does not name it", []domain.Transaction{purchase(dayIn(time.December, 6), 5000)}, false, 90000, 5000, 5000},
		{"a transfer that does not say what it is for", []domain.Transaction{unnamed}, false, 90000, 0, 10000},
		{"from another account", []domain.Transaction{elsewhere}, false, 90000, 45000, -35000},
		{"smaller purchase, bill on automatic payment", []domain.Transaction{part(6, 5000)}, true, 90000, 5000, 5000},
		{"whole, and more to the debt", []domain.Transaction{transfer(5, 90000), transfer(9, 20000)}, false, 0, 90000, 10000},
	} {
		t.Run(tt.name, func(t *testing.T) {
			budget, in := loanBudget()
			in.Recurring[0].Autopay = tt.autopay
			in.Transactions = tt.txns
			v := EvaluateViewBudget(budget, in)
			if !v.Valid || v.CommitmentError != nil {
				t.Fatalf("view failed: %+v", v)
			}
			if v.Committed.Required != usdMinor(tt.reserved) || v.Status.Spent != usdMinor(tt.spent) || v.FreeAfterCommitted != usdMinor(tt.free) {
				t.Errorf("reserved %v, spent %v, free %v; want %d, %d, %d", v.Committed.Required, v.Status.Spent, v.FreeAfterCommitted, tt.reserved, tt.spent, tt.free)
			}
		})
	}
}

// The payment of a small bill is not taken for a part of a larger one with the
// same name, whichever comes first in the list.
func TestWholePaymentIsNoPartOfAnotherBill(t *testing.T) {
	for _, smallFirst := range []bool{true, false} {
		budget, in := loanBudget()
		budget.Limit = usdMinor(200000)
		small := in.Recurring[0]
		small.ID, small.Amount = "small", usdMinor(-45000)
		in.Recurring = append(in.Recurring, small)
		if smallFirst {
			in.Recurring[0], in.Recurring[1] = in.Recurring[1], in.Recurring[0]
		}
		in.Transactions = []domain.Transaction{loanTransfer(dayIn(time.December, 5), 45000)}
		v := EvaluateViewBudget(budget, in)
		if v.Committed.Required != usdMinor(90000) || len(v.Committed.Items) != 1 || v.Committed.Items[0].RecurringID != "bill" {
			t.Errorf("small first %v: reserved %v, %+v", smallFirst, v.Committed.Required, v.Committed.Items)
		}
	}
}
