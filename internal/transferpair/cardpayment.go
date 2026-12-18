// SPDX-License-Identifier: MIT

package transferpair

import (
	"strings"

	"github.com/monstercameron/CashFlux/internal/domain"
)

// # Card payments imported as two rows
//
// A bank feed sends a credit-card payment twice: once as money leaving the
// checking account and once as money arriving on the card. Neither row says it
// is a transfer, so the card side counts as income and the checking side as
// spending, and the month shows money earned that was only moved.
//
// For's bar for acting without asking is a descriptor naming the far account
// by its mask, and card payments rarely carry one ("PAYMENT THANK YOU", "CHASE
// CREDIT CRD AUTOPAY"). CardPayment accepts different evidence, all of which
// must hold:
//
//   - the shape: money arriving on a liability from an asset account, the only
//     way a payment moves. A charge on the card matched to a deposit is not a
//     payment, so that direction is never taken;
//   - the amount and window For already requires, with exactly one candidate
//     looking from EITHER side, so two payments of the same amount in a week
//     are left for a person;
//   - something that names the movement a payment, read from the DEBT side: a
//     payment phrase in the row arriving on the card, a descriptor naming the
//     other account by its mask ("transfer from account ending in 8945", For's
//     own evidence), or what the caller knows about either row (Evidence, the
//     bank's own category).
//
// Without the last one, a refund on the card and an unrelated debit purchase of
// the same amount a few days apart would look exactly like a payment. The
// paying side's own descriptor is not enough: "payment" appears in bills and
// person-to-person transfers ("ZELLE PAYMENT TO …") as often as in card
// payments.

// ReasonCardPayment: one leg pays a debt from an asset account, and a payment
// phrase or the bank's category says so.
const ReasonCardPayment Reason = "card-payment"

// Evidence reports whether the caller knows t to be a payment beyond its
// descriptor (the bank's category). debtSide says whether t is the row
// arriving on the debt or the row leaving the paying account, since the same
// category can mean more on one side than the other.
type Evidence func(t domain.Transaction, debtSide bool) bool

// paymentPhrases name a payment in a bank descriptor, in English and Spanish.
// Matched as whole words on the lowercased text, so "pmt" does not match
// inside another word.
var paymentPhrases = []string{
	"payment", "pymt", "pmt", "autopay", "auto pay", "epay", "e-payment", "epayment",
	"thank you", "pago", "abono",
}

// DescribesPayment reports whether t's description or payee names a payment.
func DescribesPayment(t domain.Transaction) bool {
	text := " " + strings.Join(strings.FieldsFunc(strings.ToLower(t.Desc+" "+t.Payee), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r > 127)
	}), " ") + " "
	for _, p := range paymentPhrases {
		if strings.Contains(text, " "+p+" ") {
			return true
		}
	}
	return false
}

// CardPayment finds the other leg of a debt payment imported as two unlinked
// rows, and reports false unless every condition above holds. leg may be either
// side. A nil evidence relies on the debt side's descriptor alone.
func CardPayment(leg domain.Transaction, txns []domain.Transaction, accounts []domain.Account, evidence Evidence) (Match, bool) {
	if !cardPaymentLeg(leg) {
		return Match{Leg: leg}, false
	}
	m := For(leg, txns, accounts)
	if m.Confidence == Unmatched || len(m.Others) > 0 || m.Has(ReasonDescriptorDisagrees) || !cardPaymentLeg(m.Partner) {
		return m, false
	}
	debt, from := leg, m.Partner
	if !isLiability(debt, accounts) {
		debt, from = from, debt
	}
	if !isLiability(debt, accounts) || isLiability(from, accounts) || !isIncoming(debt, accounts) {
		return m, false
	}
	back := For(m.Partner, txns, accounts)
	if back.Partner.ID != leg.ID || len(back.Others) > 0 {
		return m, false
	}
	said := DescribesPayment(debt) || m.Has(ReasonDescriptorNames) ||
		(evidence != nil && (evidence(debt, true) || evidence(from, false)))
	if !said {
		return m, false
	}
	m.Reasons = append(m.Reasons, ReasonCardPayment)
	return m, true
}

// cardPaymentLeg reports whether t could be one side of an unlinked payment: a
// settled row that counts and is not already a transfer of any kind.
func cardPaymentLeg(t domain.Transaction) bool {
	return t.ID != "" && !t.IsTransfer() && t.TransferGroupID == "" && !t.Pending &&
		t.CountsInReports() && t.Amount.Amount != 0
}

func isLiability(t domain.Transaction, accounts []domain.Account) bool {
	acc, ok := domain.AccountByID(accounts, t.AccountID)
	return ok && acc.IsLiability()
}
