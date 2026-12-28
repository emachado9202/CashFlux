// SPDX-License-Identifier: MIT

package budgeting

import (
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/monstercameron/CashFlux/internal/currency"
	"github.com/monstercameron/CashFlux/internal/dateutil"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/smoothing"
)

// CommittedItem is one recurring's contribution to a budget's committed total,
// kept for explainability (the "no black boxes" rule) — the row can name each
// commitment, e.g. "Netflix $16" or "set-aside for Insurance $50".
type CommittedItem struct {
	// RecurringID is the recurring cash flow this commitment comes from.
	RecurringID string
	// Label is the recurring's plain-English label.
	Label string
	// Amount is the still-to-come amount this period (positive magnitude).
	Amount money.Money
	// Smoothed is true when this is an off-period sinking-fund set-aside (XC3)
	// rather than a directly-expected recurring charge (XC4).
	Smoothed bool
}

// CommittedWithRates is the FX-aware committed calculation. Recurring amounts
// and smoothing accruals are converted into the budget's remaining currency;
// missing rates and arithmetic overflow are returned as errors.
func CommittedWithRates(budget domain.Budget, recurrings []domain.Recurring, posted []domain.Transaction, remaining money.Money, start, end time.Time, rates currency.Rates) (CommittedResult, error) {
	return CommittedWithAccounts(budget, recurrings, posted, nil, remaining, start, end, rates)
}

// CommittedWithAccounts is CommittedWithRates with the household's accounts, so
// that a transfer into savings does not count as paying a bill of the same size
// unless it is linked to that bill.
func CommittedWithAccounts(budget domain.Budget, recurrings []domain.Recurring, posted []domain.Transaction, accounts []domain.Account, remaining money.Money, start, end time.Time, rates currency.Rates) (CommittedResult, error) {
	cur := remaining.Currency
	var committedRaw, paidByTransfer int64
	var items []CommittedItem
	claimed := make([]bool, len(posted))
	accountByID := accountsByID(accounts)
	convert := func(amount int64, from, id string) (int64, error) {
		mag, err := money.Abs(amount)
		if err != nil {
			return 0, fmt.Errorf("recurring %q amount: %w", id, err)
		}
		converted, err := rates.Convert(money.New(mag, from), cur)
		if err != nil {
			return 0, fmt.Errorf("convert recurring %q to %s: %w", id, cur, err)
		}
		return converted.Amount, nil
	}
	for _, r := range recurrings {
		if !r.Active() || !r.Amount.IsNegative() || r.CategoryID == "" || !budget.TracksCategory(r.CategoryID) {
			continue
		}
		mag, err := money.Abs(r.Amount.Amount)
		if err != nil {
			return CommittedResult{}, fmt.Errorf("recurring %q magnitude: %w", r.ID, err)
		}
		if mag == 0 {
			continue
		}
		if r.Smooths() {
			if smoothing.LandsIn(r, start, end) {
				continue
			}
			accrual := smoothing.MonthlyAccrual(r)
			if accrual <= 0 {
				continue
			}
			converted, err := convert(accrual, r.Amount.Currency, r.ID)
			if err != nil {
				return CommittedResult{}, err
			}
			periodAccrual, err := PeriodEquivalent(money.New(converted, cur), domain.PeriodMonthly, budget.Period)
			if err != nil {
				return CommittedResult{}, fmt.Errorf("scale recurring %q set-aside to budget period: %w", r.ID, err)
			}
			committedRaw, err = money.Add(committedRaw, periodAccrual.Amount)
			if err != nil {
				return CommittedResult{}, fmt.Errorf("sum committed recurring amounts: %w", err)
			}
			items = append(items, CommittedItem{RecurringID: r.ID, Label: r.Label, Amount: periodAccrual, Smoothed: true})
			continue
		}
		expected := len(smoothing.OccurrencesIn(r, start, end))
		if expected == 0 {
			continue
		}
		postedCount, transferPaid, err := claimPostedMatchesWithRates(budget, posted, claimed, accountByID, r, mag, expected, start, end, cur, rates)
		if err != nil {
			return CommittedResult{}, err
		}
		paidByTransfer, err = money.Add(paidByTransfer, transferPaid)
		if err != nil {
			return CommittedResult{}, fmt.Errorf("sum bills paid by transfer: %w", err)
		}
		notPosted := expected - postedCount
		if notPosted <= 0 {
			continue
		}
		converted, err := convert(mag, r.Amount.Currency, r.ID)
		if err != nil {
			return CommittedResult{}, err
		}
		amount, err := money.Mul(converted, int64(notPosted))
		if err != nil {
			return CommittedResult{}, fmt.Errorf("scale recurring %q commitment: %w", r.ID, err)
		}
		committedRaw, err = money.Add(committedRaw, amount)
		if err != nil {
			return CommittedResult{}, fmt.Errorf("sum committed recurring amounts: %w", err)
		}
		items = append(items, CommittedItem{RecurringID: r.ID, Label: r.Label, Amount: money.New(amount, cur)})
	}
	// Transfers are not spending, so a bill paid by one is still in remaining.
	rem, err := money.Sub(remaining.Amount, paidByTransfer)
	if err != nil {
		return CommittedResult{}, fmt.Errorf("deduct bills paid by transfer: %w", err)
	}
	return splitCommitted(committedRaw, paidByTransfer, rem, cur, items), nil
}

// paidByTransferIn sums what transfers paid in [start, end) of the bills of a
// budget. Unlike CommittedWithAccounts it says nothing of bills still to come,
// so it also fits a period that has ended.
func paidByTransferIn(budget domain.Budget, recurrings []domain.Recurring, posted []domain.Transaction, accounts []domain.Account, start, end time.Time, targetCurrency string, rates currency.Rates) (money.Money, error) {
	var total int64
	claimed := make([]bool, len(posted))
	accountByID := accountsByID(accounts)
	for _, r := range recurrings {
		if !r.Active() || !r.Amount.IsNegative() || r.CategoryID == "" || !budget.TracksCategory(r.CategoryID) || r.Smooths() {
			continue
		}
		mag, err := money.Abs(r.Amount.Amount)
		if err != nil {
			return money.Money{}, fmt.Errorf("recurring %q magnitude: %w", r.ID, err)
		}
		expected := len(smoothing.OccurrencesIn(r, start, end))
		if mag == 0 || expected == 0 {
			continue
		}
		_, paid, err := claimPostedMatchesWithRates(budget, posted, claimed, accountByID, r, mag, expected, start, end, targetCurrency, rates)
		if err != nil {
			return money.Money{}, err
		}
		if total, err = money.Add(total, paid); err != nil {
			return money.Money{}, fmt.Errorf("sum bills paid by transfer: %w", err)
		}
	}
	return money.New(total, targetCurrency), nil
}

func accountsByID(accounts []domain.Account) map[string]domain.Account {
	out := make(map[string]domain.Account, len(accounts))
	for _, account := range accounts {
		out[account.ID] = account
	}
	return out
}

// splitCommitted clips the required amount to what is left after the bills that
// transfers paid.
func splitCommitted(required, paidByTransfer, rem int64, cur string, items []CommittedItem) CommittedResult {
	committed := max(min(required, rem), 0)
	return CommittedResult{
		Required:       money.New(required, cur),
		PaidByTransfer: money.New(paidByTransfer, cur),
		Committed:      money.New(committed, cur),
		Free:           money.New(rem-committed, cur),
		Items:          items,
	}
}

// CommittedResult splits a budget's remaining money into the part already
// spoken-for by recurring commitments this period (Committed) and the part
// genuinely free to spend (Free). Committed + PaidByTransfer + Free always equals
// Remaining, so the meter and the "free" figure reconcile exactly.
type CommittedResult struct {
	// Required is the full outstanding amount, before clipping to available
	// funds for the meter. Remaining minus Required can reveal a shortfall.
	Required money.Money
	// PaidByTransfer is what transfers paid of this period's bills, such as a
	// loan payment from checking. A transfer is not spending, so this stays
	// deducted: paying the bill must not free its room again.
	PaidByTransfer money.Money
	// Committed is remaining money already claimed by recurring items expected
	// this period but not yet posted, plus smoothed off-period set-asides.
	Committed money.Money
	// Free is Remaining minus PaidByTransfer and Committed (below zero only when
	// Remaining minus PaidByTransfer already is).
	Free money.Money
	// Items enumerates each commitment for the explainer caption.
	Items []CommittedItem
}

// amountTolerance is the minor-unit slack allowed when matching a posted
// transaction to an expected recurring charge (v1: exact category + amount within
// 1% of the recurring's magnitude, minimum 1 unit).
func amountTolerance(magnitude int64) int64 {
	tol := magnitude / 100
	if tol < 1 {
		tol = 1
	}
	return tol
}

// abs64 returns the absolute value of a signed minor-unit amount.
func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

// Committed derives the committed-vs-free split for a budget over its own period
// [start, end). It maps each recurring whose category the budget tracks to the
// amount still expected this period:
//
//   - A non-smoothed recurring contributes its expected occurrences in the period
//     minus those already posted (matched by tracked category + amount within
//     tolerance), each at the recurring's magnitude.
//   - A smoothed annual/quarterly recurring (XC3) contributes its virtual monthly
//     set-aside as committed in OFF periods; in its landing period it contributes
//     nothing (the accrued fund offsets the large posted charge elsewhere).
//
// remaining is the budget's remaining money for the period (limit minus spent).
// Committed is capped so it never exceeds a positive remaining; Free is the
// balance. When remaining is zero or negative (budget met or over), Committed is
// zero and Free carries the remaining as-is.
func Committed(budget domain.Budget, recurrings []domain.Recurring, posted []domain.Transaction, remaining money.Money, start, end time.Time) CommittedResult {
	cur := remaining.Currency

	var committedRaw, paidByTransfer int64
	var items []CommittedItem
	claimed := make([]bool, len(posted))
	for _, r := range recurrings {
		if r.CategoryID == "" || !budget.TracksCategory(r.CategoryID) {
			continue
		}
		mag := abs64(r.Amount.Amount)
		if mag == 0 {
			continue
		}

		if r.Smooths() {
			if smoothing.LandsIn(r, start, end) {
				continue // landing period — fund covers it, no committed set-aside
			}
			accrual := smoothing.MonthlyAccrual(r)
			if accrual <= 0 {
				continue
			}
			committedRaw += accrual
			items = append(items, CommittedItem{
				RecurringID: r.ID, Label: r.Label,
				Amount: money.New(accrual, cur), Smoothed: true,
			})
			continue
		}

		expected := len(smoothing.OccurrencesIn(r, start, end))
		if expected == 0 {
			continue
		}
		postedCount, transferPaid, _ := claimPostedMatchesWithRates(budget, posted, claimed, nil, r, mag, expected, start, end, cur, currency.Rates{Base: r.Amount.Currency})
		paidByTransfer += transferPaid
		notPosted := expected - postedCount
		if notPosted <= 0 {
			continue
		}
		amt := mag * int64(notPosted)
		committedRaw += amt
		items = append(items, CommittedItem{
			RecurringID: r.ID, Label: r.Label,
			Amount: money.New(amt, cur), Smoothed: false,
		})
	}

	return splitCommitted(committedRaw, paidByTransfer, remaining.Amount-paidByTransfer, cur, items)
}

// countPostedMatches counts posted expense transactions in [start, end) that plausibly
// settle recurring r: a tracked-category expense whose magnitude is within tolerance of
// the recurring's amount. Split lines are matched per-line against the tracked category.
func countPostedMatches(budget domain.Budget, posted []domain.Transaction, r domain.Recurring, mag int64, start, end time.Time) int {
	n, _ := countPostedMatchesWithRates(budget, posted, r, mag, start, end, currency.Rates{Base: r.Amount.Currency})
	return n
}

func countPostedMatchesWithRates(budget domain.Budget, posted []domain.Transaction, r domain.Recurring, mag int64, start, end time.Time, rates currency.Rates) (int, error) {
	contributions, err := postedContributions(budget, posted, r, mag, start, end, rates)
	return len(contributions), err
}

// postedMatch is one posted transaction that may have paid a bill.
type postedMatch struct {
	index      int
	isTransfer bool
	amount     money.Money
}

// claimPostedMatchesWithRates matches at most limit unclaimed posted
// transactions to recurring schedule r, preferring description/label matches
// before falling back to same-category-and-amount matches (#138). Outgoing
// transfer legs (e.g. checking → auto loan payments) also settle matching bills
// when their amount is within tolerance, they satisfy account/destination rules,
// and they explicitly or strictly identify the bill; their converted total is
// returned in transferPaid so the budget keeps that money deducted from Free.
// Each matched transaction index is marked claimed so one posting never clears
// two bills.
func claimPostedMatchesWithRates(budget domain.Budget, posted []domain.Transaction, claimed []bool, accounts map[string]domain.Account, r domain.Recurring, mag int64, limit int, start, end time.Time, targetCurrency string, rates currency.Rates) (int, int64, error) {
	if limit <= 0 {
		return 0, 0, nil
	}
	tol := amountTolerance(mag)
	labelNorm := normalizeBillText(r.Label)
	var expenseLabelMatches []postedMatch
	var transferLabelMatches []postedMatch
	var expenseAmountMatches []postedMatch
	var transferAmountMatches []postedMatch
	for i, t := range posted {
		if i < len(claimed) && claimed[i] {
			continue
		}
		if !dateutil.InRange(t.Date, start, end) {
			continue
		}
		if t.IsTransfer() {
			matched, byLabel := transferMatchesRecurring(budget, r, t, accounts, labelNorm)
			if !matched {
				continue
			}
			full, err := t.Amount.AbsChecked()
			if err != nil {
				return 0, 0, err
			}
			// Without a rate nobody can say that the transfer paid this bill.
			if within, err := withinBillTolerance(r, full, mag, tol, rates); err != nil || !within {
				continue
			}
			m := postedMatch{index: i, isTransfer: true, amount: full}
			if byLabel {
				transferLabelMatches = append(transferLabelMatches, m)
			} else {
				transferAmountMatches = append(transferAmountMatches, m)
			}
			continue
		}
		_, ok, err := ContributionChecked(budget, t, nil)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			continue
		}
		candidate := domain.Budget{CategoryID: r.CategoryID, Direction: budget.Direction}
		full, ok, err := ContributionChecked(candidate, t, nil)
		if err != nil {
			return 0, 0, err
		}
		if !ok {
			continue
		}
		within, err := withinBillTolerance(r, full, mag, tol, rates)
		if err != nil {
			return 0, 0, err
		}
		if !within {
			continue
		}
		m := postedMatch{index: i}
		if matchesBillLabel(labelNorm, t) {
			expenseLabelMatches = append(expenseLabelMatches, m)
		} else {
			expenseAmountMatches = append(expenseAmountMatches, m)
		}
	}
	candidates := make([]postedMatch, 0, len(expenseLabelMatches)+len(transferLabelMatches)+len(expenseAmountMatches)+len(transferAmountMatches))
	candidates = append(candidates, expenseLabelMatches...)
	candidates = append(candidates, transferLabelMatches...)
	candidates = append(candidates, expenseAmountMatches...)
	candidates = append(candidates, transferAmountMatches...)
	count := 0
	var transferPaid int64
	for _, m := range candidates {
		if count >= limit {
			break
		}
		if m.isTransfer {
			converted, err := rates.Convert(m.amount, targetCurrency)
			if err != nil {
				return 0, 0, fmt.Errorf("convert transfer-paid recurring %q to %s: %w", r.ID, targetCurrency, err)
			}
			transferPaid, err = money.Add(transferPaid, converted.Amount)
			if err != nil {
				return 0, 0, fmt.Errorf("sum transfer-paid recurring %q: %w", r.ID, err)
			}
		}
		if m.index < len(claimed) {
			claimed[m.index] = true
		}
		count++
	}
	return count, transferPaid, nil
}

// withinBillTolerance reports whether a posted payment is about as large as the
// bill, compared in the bill's currency.
func withinBillTolerance(r domain.Recurring, full money.Money, mag, tol int64, rates currency.Rates) (bool, error) {
	converted, err := rates.Convert(full, r.Amount.Currency)
	if err != nil {
		return false, fmt.Errorf("match recurring %q contribution: %w", r.ID, err)
	}
	delta, err := money.Sub(converted.Amount, mag)
	if err != nil {
		return false, err
	}
	difference, err := money.Abs(delta)
	if err != nil {
		return false, err
	}
	return difference <= tol, nil
}

// normalizeBillText lowers the case and collapses the spaces of a bill's name.
func normalizeBillText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// containsWholePhrase reports whether haystack contains needle as a complete
// phrase on word boundaries, never matching a short transaction text against a
// longer bill label in reverse.
func containsWholePhrase(haystack, needle string) bool {
	if needle == "" || len(haystack) < len(needle) {
		return false
	}
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }
	startRune, _ := utf8.DecodeRuneInString(needle)
	endRune, _ := utf8.DecodeLastRuneInString(needle)
	needLeft := isWord(startRune)
	needRight := isWord(endRune)
	for off := 0; off <= len(haystack)-len(needle); {
		idx := strings.Index(haystack[off:], needle)
		if idx < 0 {
			return false
		}
		pos := off + idx
		leftOK := !needLeft || pos == 0
		if !leftOK {
			prev, _ := utf8.DecodeLastRuneInString(haystack[:pos])
			leftOK = !isWord(prev)
		}
		end := pos + len(needle)
		rightOK := !needRight || end == len(haystack)
		if !rightOK {
			next, _ := utf8.DecodeRuneInString(haystack[end:])
			rightOK = !isWord(next)
		}
		if leftOK && rightOK {
			return true
		}
		_, size := utf8.DecodeRuneInString(haystack[pos:])
		off = pos + size
	}
	return false
}

// matchesBillLabel reports whether a posted transaction names the bill.
func matchesBillLabel(labelNorm string, t domain.Transaction) bool {
	if labelNorm == "" {
		return false
	}
	for _, field := range []string{t.Note, t.Desc, t.Payee} {
		if containsWholePhrase(normalizeBillText(field), labelNorm) {
			return true
		}
	}
	return false
}

// transferMatchesRecurring reports whether an outgoing transfer can have paid
// the bill, and whether it names the bill. A transfer to an account that is not
// a debt pays a bill only when its category or bill link says so.
func transferMatchesRecurring(budget domain.Budget, r domain.Recurring, t domain.Transaction, accounts map[string]domain.Account, labelNorm string) (matched, byLabel bool) {
	if !t.IsTransfer() || !t.Amount.IsNegative() || !t.CountsInReports() {
		return false, false
	}
	if !ownsTransactionScope(budget, t) {
		return false, false
	}
	if r.AccountID != "" && t.AccountID != r.AccountID && t.TransferAccountID != r.AccountID && t.BillAccountID != r.AccountID {
		return false, false
	}
	if t.BillAccountID != "" && t.BillAccountID != t.TransferAccountID && t.BillAccountID != r.AccountID {
		return false, false
	}
	labelMatch := matchesBillLabel(labelNorm, t)
	explicitCategory := r.CategoryID != "" && t.CategoryID == r.CategoryID
	explicitBillLink := t.BillAccountID != "" && ((r.AccountID != "" && t.BillAccountID == r.AccountID) || (t.BillAccountID == t.TransferAccountID && labelMatch))
	if dest, ok := accounts[t.TransferAccountID]; ok && !dest.IsLiability() && !explicitCategory && !explicitBillLink {
		return false, false
	}
	if labelMatch {
		return true, true
	}
	if explicitCategory || explicitBillLink {
		return true, false
	}
	return false, false
}

func postedContributions(budget domain.Budget, posted []domain.Transaction, r domain.Recurring, mag int64, start, end time.Time, rates currency.Rates) ([]money.Money, error) {
	tol := amountTolerance(mag)
	var out []money.Money
	for _, t := range posted {
		if !dateutil.InRange(t.Date, start, end) {
			continue
		}
		// Membership and validity are decided by the shared contribution rule before
		// matching the full recurring charge. The offset uses only the owned portion.
		amount, ok, err := ContributionChecked(budget, t, nil)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		candidate := domain.Budget{CategoryID: r.CategoryID, Direction: budget.Direction}
		full, ok, err := ContributionChecked(candidate, t, nil)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		within, err := withinBillTolerance(r, full, mag, tol, rates)
		if err != nil {
			return nil, err
		}
		if within {
			out = append(out, amount)
		}
	}
	return out, nil
}
