// SPDX-License-Identifier: MIT

package transferpair

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/domain"
)

func TestDescribesPayment(t *testing.T) {
	tests := []struct {
		desc string
		want bool
	}{
		{"PAYMENT THANK YOU", true},
		{"CHASE CREDIT CRD AUTOPAY 241203", true},
		{"AMEX EPAYMENT ACH PMT", true},
		{"Online Payment - Thank You", true},
		{"Pago tarjeta de crédito", true},
		{"DISCOVER E-PAYMENT 1234", true},
		{"AMAZON MKTPLACE", false},
		{"Refund: shoes", false},
		{"SHIPMTS INC", false}, // "pmt" only as a whole word
	}
	for _, tt := range tests {
		if got := DescribesPayment(domain.Transaction{Desc: tt.desc}); got != tt.want {
			t.Errorf("DescribesPayment(%q) = %v, want %v", tt.desc, got, tt.want)
		}
	}
}

func TestCardPayment(t *testing.T) {
	never := func(domain.Transaction, bool) bool { return false }
	pending := tx("p", "card", "PAYMENT THANK YOU", 25000, day(11))
	pending.Pending = true
	linked := asTransfer(tx("l", "chk", "CHASE CREDIT CRD AUTOPAY", -25000, day(10)), "sav")
	tests := []struct {
		name     string
		leg      string
		txns     []domain.Transaction
		evidence Evidence
		partner  string // "" means no pair
	}{
		{
			name: "both descriptors, asked from the card",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "CHASE CREDIT CRD AUTOPAY", -25000, day(10)),
				tx("in", "card", "PAYMENT THANK YOU", 25000, day(11)),
			},
			partner: "out",
		},
		{
			name: "asked from the checking side",
			leg:  "out",
			txns: []domain.Transaction{
				tx("out", "chk", "APPLECARD GSBANK", -25000, day(10)),
				tx("in", "card", "Payment - thank you", 25000, day(12)),
			},
			partner: "in",
		},
		{
			name: "the card names the paying account instead of saying payment",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "APPLECARD GSBANK", -20000, day(10)),
				tx("in", "card", "ACH Deposit Internet transfer from account ending in 8945", 20000, day(11)),
			},
			partner: "out",
		},
		{
			name: "a payment word only on the paying side is not enough",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "ZELLE PAYMENT TO ALEX", -20000, day(10)),
				tx("in", "card", "TARGET REFUND", 20000, day(12)),
			},
		},
		{
			name: "the bank's category on the paying side counts",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "GSBANK 0099", -20000, day(10)),
				tx("in", "card", "ACH CREDIT", 20000, day(11)),
			},
			evidence: func(t domain.Transaction, debtSide bool) bool { return t.ID == "out" && !debtSide },
			partner:  "out",
		},
		{
			name: "loan payment counts too",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "CNS LOAN PMT", -42000, day(3)),
				tx("in", "cns", "Loan payment", 42000, day(3)),
			},
			partner: "out",
		},
		{
			name: "no descriptor, but the bank's category says payment",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "GSBANK 0099", -25000, day(10)),
				tx("in", "card", "ACH CREDIT", 25000, day(10)),
			},
			evidence: func(t domain.Transaction, debtSide bool) bool { return t.ID == "in" && debtSide },
			partner:  "out",
		},
		{
			name: "refund on the card and a debit purchase of the same amount",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "TARGET 1234", -25000, day(10)),
				tx("in", "card", "TARGET REFUND", 25000, day(11)),
			},
			evidence: never,
		},
		{
			name: "a charge on the card matched to a deposit is not a payment",
			leg:  "in",
			txns: []domain.Transaction{
				tx("in", "chk", "PAYMENT RECEIVED", 25000, day(10)),
				tx("out", "card", "PAYMENT TO VENMO", -25000, day(10)),
			},
		},
		{
			name: "two payments of the same amount that week",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out1", "chk", "CARD PAYMENT", -25000, day(10)),
				tx("out2", "sav", "CARD PAYMENT", -25000, day(11)),
				tx("in", "card", "PAYMENT THANK YOU", 25000, day(11)),
			},
		},
		{
			name: "two card credits for one checking payment",
			leg:  "in1",
			txns: []domain.Transaction{
				tx("out", "chk", "CARD PAYMENT", -25000, day(10)),
				tx("in1", "card", "PAYMENT THANK YOU", 25000, day(11)),
				tx("in2", "cns", "PAYMENT THANK YOU", 25000, day(11)),
			},
		},
		{
			name: "between two asset accounts",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "PAYMENT", -25000, day(10)),
				tx("in", "sav", "PAYMENT", 25000, day(10)),
			},
		},
		{
			name: "a pending card row waits until it posts",
			leg:  "p",
			txns: []domain.Transaction{
				tx("out", "chk", "CARD PAYMENT", -25000, day(10)),
				pending,
			},
		},
		{
			name: "the other side is already linked elsewhere",
			leg:  "in",
			txns: []domain.Transaction{
				linked,
				tx("in", "card", "PAYMENT THANK YOU", 25000, day(11)),
			},
		},
		{
			name: "outside the window",
			leg:  "in",
			txns: []domain.Transaction{
				tx("out", "chk", "CARD PAYMENT", -25000, day(1)),
				tx("in", "card", "PAYMENT THANK YOU", 25000, day(9)),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var leg domain.Transaction
			for _, r := range tt.txns {
				if r.ID == tt.leg {
					leg = r
				}
			}
			m, ok := CardPayment(leg, tt.txns, accounts(), tt.evidence)
			if tt.partner == "" {
				if ok {
					t.Fatalf("paired with %q, want no pair (reasons %v)", m.Partner.ID, m.Reasons)
				}
				return
			}
			if !ok || m.Partner.ID != tt.partner {
				t.Fatalf("got ok=%v partner %q, want %q (reasons %v)", ok, m.Partner.ID, tt.partner, m.Reasons)
			}
			if !m.Has(ReasonCardPayment) {
				t.Errorf("reasons = %v, want %s", m.Reasons, ReasonCardPayment)
			}
		})
	}
}
