// SPDX-License-Identifier: MIT

// Package bankfeedview decides what the bank feed screens say and offer: a
// connection's status line, how many of the server's bank connections are
// left, which bank accounts still need a CashFlux account, which accounts one
// can be linked to, the notice after an import and the balance notes. It holds
// no browser code, so the screens stay thin renderers over tested decisions.
//
// Text is returned as Phrase values (a catalog key and its arguments) so the
// caller translates them; this package never formats user text itself.
package bankfeedview

import (
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// Phrase is one translatable piece of text: a catalog key and its arguments.
// The zero Phrase means "nothing to say".
type Phrase struct {
	Key  string
	Args []any
}

// Empty reports whether p says nothing.
func (p Phrase) Empty() bool { return p.Key == "" }

func phrase(key string, args ...any) Phrase { return Phrase{Key: key, Args: args} }

// StatusKind is the state of one bank connection as the person sees it.
type StatusKind int

// Connection states.
const (
	// StatusUpToDate is a working connection the server has fetched.
	StatusUpToDate StatusKind = iota
	// StatusWaiting is a working connection the server has not fetched yet.
	StatusWaiting
	// StatusNeedsSignin is a connection the bank closed until the person signs
	// in again at the bank.
	StatusNeedsSignin
	// StatusRemoved is a disconnected connection.
	StatusRemoved
	// StatusUnknown is a state this version does not know.
	StatusUnknown
)

// statusRemoved is the server's state for a disconnected login. The server's
// Status call leaves those out today; the screen still handles one.
const statusRemoved = "removed"

// StatusLine is what the screen says about a connection.
type StatusLine struct {
	Kind StatusKind
	// Text is the status line. It may embed Ago, which the caller translates
	// first and passes as Text's only argument when Ago is not empty.
	Text Phrase
	Ago  Phrase
	// CanRepair offers "Fix it", which reopens the bank sign-in for the login.
	CanRepair bool
}

// Status is the plain status line of a bank connection at now.
func Status(c backendrpc.BankConnection, now time.Time) StatusLine {
	switch c.Status {
	case backendrpc.BankConnectionActive:
		if c.LastSuccessAt.IsZero() {
			return StatusLine{Kind: StatusWaiting, Text: phrase("bankfeed.statusWaiting")}
		}
		return StatusLine{Kind: StatusUpToDate, Text: phrase("bankfeed.statusUpToDate"), Ago: Ago(c.LastSuccessAt, now)}
	case backendrpc.BankConnectionNeedsSignin:
		return StatusLine{Kind: StatusNeedsSignin, Text: phrase("bankfeed.statusNeedsSignin"), CanRepair: true}
	case statusRemoved:
		return StatusLine{Kind: StatusRemoved, Text: phrase("bankfeed.statusRemoved")}
	default:
		return StatusLine{Kind: StatusUnknown, Text: phrase("bankfeed.statusUnknown")}
	}
}

// Ago says how long before now t was, in words: "just now", "5 minutes ago",
// "yesterday", "3 days ago". A t after now (a fast clock) reads "just now".
func Ago(t, now time.Time) Phrase {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return phrase("bankfeed.agoJustNow")
	case d < 2*time.Minute:
		return phrase("bankfeed.agoMinute")
	case d < time.Hour:
		return phrase("bankfeed.agoMinutes", int(d/time.Minute))
	case d < 2*time.Hour:
		return phrase("bankfeed.agoHour")
	case d < 24*time.Hour:
		return phrase("bankfeed.agoHours", int(d/time.Hour))
	case d < 48*time.Hour:
		return phrase("bankfeed.agoDay")
	default:
		return phrase("bankfeed.agoDays", int(d/(24*time.Hour)))
	}
}

// LowConnections is how few remaining connections make the screen warn and ask
// for confirmation before a new one. It matches the server's own threshold.
const LowConnections = 5

// Budget is how many of the server's bank connections are used and left. The
// server counts every login ever linked, removed ones included, because the provider
// does not give a removed one back.
type Budget struct {
	Used, Limit, Remaining int
	// Limited is false when the server reports no limit (Limit 0).
	Limited bool
	// Low is true when a few connections are left: the screen warns, and a new
	// connection needs the person's confirmation.
	Low bool
	// Full is true when none are left: a new connection is refused. Repairing
	// an existing one is still allowed.
	Full bool
}

// NewBudget reads the server's counts.
func NewBudget(used, limit int) Budget {
	b := Budget{Used: used, Limit: limit, Limited: limit > 0}
	if !b.Limited {
		return b
	}
	b.Remaining = limit - used
	if b.Remaining < 0 {
		b.Remaining = 0
	}
	b.Full = b.Remaining == 0
	b.Low = !b.Full && b.Remaining <= LowConnections
	return b
}

// Counter is the "N of 100 bank connections used" line; empty without a limit.
func (b Budget) Counter() Phrase {
	if !b.Limited {
		return Phrase{}
	}
	return phrase("bankfeed.used", b.Used, b.Limit)
}

// Warning is the note shown when few or no connections remain.
func (b Budget) Warning() Phrase {
	switch {
	case b.Full:
		return phrase("bankfeed.usedAll")
	case b.Low && b.Remaining == 1:
		return phrase("bankfeed.lowOne")
	case b.Low:
		return phrase("bankfeed.lowMany", b.Remaining)
	default:
		return Phrase{}
	}
}

// StartRefusal is why the server would not start a new connection.
type StartRefusal int

// Start refusals.
const (
	// StartFailed is any other failure.
	StartFailed StartRefusal = iota
	// StartNeedsConfirm means few connections are left and the person must
	// confirm before using one (StartLink{UseLastConnections}).
	StartNeedsConfirm
	// StartAtLimit means no connections are left.
	StartAtLimit
	// StartKeyMismatch means this device's bank key is not the registered one.
	StartKeyMismatch
)

// RefusalFor maps the server's status code and structured reason for a refused
// StartLink.
func RefusalFor(code, reason string) StartRefusal {
	if reason == backendrpc.BankErrKeyMismatch {
		return StartKeyMismatch
	}
	switch code {
	case "FailedPrecondition":
		return StartNeedsConfirm
	case "ResourceExhausted":
		return StartAtLimit
	default:
		return StartFailed
	}
}

// UnlinkedAccount is a bank account no CashFlux account is linked to yet.
type UnlinkedAccount struct {
	EnrollmentID string
	Institution  string
	Account      bankfeed.BankAccountSnapshot
}

// Unlinked lists the bank accounts that still need a CashFlux account: the
// accounts the server lists for each connection plus the ones the last import
// reported (fromImport), minus the ones an account in the
// dataset already links. Accounts of a login the server no longer lists are
// left out: linking them would feed nothing. Sorted by bank, then name.
func Unlinked(conns []backendrpc.BankConnection, fromImport []bankfeed.BankAccountSnapshot, accounts []domain.Account) []UnlinkedAccount {
	linked := map[string]bool{}
	for _, a := range accounts {
		if a.IsLinked() {
			linked[a.BankLink.ExternalAccountID] = true
		}
	}
	institutions := map[string]string{}
	seen := map[string]bool{}
	var out []UnlinkedAccount
	add := func(enrollmentID, institution string, acct bankfeed.BankAccountSnapshot) {
		if acct.AccountID == "" || seen[acct.AccountID] || linked[acct.AccountID] {
			return
		}
		seen[acct.AccountID] = true
		acct.EnrollmentID = enrollmentID
		out = append(out, UnlinkedAccount{EnrollmentID: enrollmentID, Institution: institution, Account: acct})
	}
	for _, c := range conns {
		if c.Status == statusRemoved {
			continue
		}
		institutions[c.EnrollmentID] = c.Institution
		for _, b := range c.Accounts {
			add(c.EnrollmentID, c.Institution, BankAccountFor(b, c))
		}
	}
	for _, acct := range fromImport {
		institution, ok := institutions[acct.EnrollmentID]
		if !ok {
			continue
		}
		add(acct.EnrollmentID, institution, acct)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Institution != out[j].Institution {
			return out[i].Institution < out[j].Institution
		}
		if out[i].Account.Name != out[j].Account.Name {
			return out[i].Account.Name < out[j].Account.Name
		}
		return out[i].Account.AccountID < out[j].Account.AccountID
	})
	return out
}

// BankAccountFor turns an account the server lists for a connection into the
// bank account appstate.CreateAccountFromBank takes. It carries no balance:
// the first import brings that.
func BankAccountFor(b backendrpc.BankAccount, c backendrpc.BankConnection) bankfeed.BankAccountSnapshot {
	return bankfeed.BankAccountSnapshot{
		AccountID: b.AccountID, EnrollmentID: c.EnrollmentID, Name: b.Name, Type: b.Type, Subtype: b.Subtype,
		Mask: b.LastFour, Balances: bankfeed.PlaidBalances{ISOCurrencyCode: b.Currency},
	}
}

// LinkCandidates are the accounts a bank account can be linked to: accounts
// that are not archived, not linked already, and kept in the bank account's
// currency. An account stored without a currency counts as the household's
// base currency. Sorted by name.
func LinkCandidates(bank bankfeed.BankAccountSnapshot, accounts []domain.Account, baseCurrency string) []domain.Account {
	want := bank.Currency()
	base := strings.ToUpper(strings.TrimSpace(baseCurrency))
	var out []domain.Account
	for _, a := range accounts {
		if a.Archived || a.IsLinked() {
			continue
		}
		cur := strings.ToUpper(strings.TrimSpace(a.Currency))
		if cur == "" {
			cur = base
		}
		if want == "" || cur != want {
			continue
		}
		out = append(out, a)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// BankAccountLabel names a bank account in a list: "Checking ··1234".
func BankAccountLabel(acct bankfeed.BankAccountSnapshot) Phrase {
	name := strings.TrimSpace(acct.Name)
	if name == "" {
		name = strings.TrimSpace(acct.Subtype)
	}
	if digits := strings.TrimSpace(acct.Mask); digits != "" {
		return phrase("bankfeed.accountWithDigits", name, digits)
	}
	return phrase("bankfeed.account", name)
}

// Unsupported says why a bank account can't be added or linked, and false
// when it can: an investment account's holdings are not transactions the feed
// can follow, and CashFlux has no account kind for some other types.
func Unsupported(acct bankfeed.BankAccountSnapshot) (Phrase, bool) {
	_, err := appstate.BankAccountType(acct)
	switch {
	case err == nil:
		return Phrase{}, false
	case errors.Is(err, appstate.ErrBankInvestmentAccount):
		return phrase("bankfeed.investmentUnsupported"), true
	default:
		return phrase("bankfeed.unsupportedType"), true
	}
}

// LinkedLabel is the account form's "Linked to Chase ··1234" line for a linked
// account. The bank's name and last four digits come from the server's list of
// connections when it has them, else from the account itself.
func LinkedLabel(a domain.Account, conns []backendrpc.BankConnection) Phrase {
	if !a.IsLinked() {
		return Phrase{}
	}
	institution := strings.TrimSpace(a.Institution)
	digits := a.MaskDigits()
	for _, c := range conns {
		if c.EnrollmentID != a.BankLink.EnrollmentID {
			continue
		}
		if name := strings.TrimSpace(c.Institution); name != "" {
			institution = name
		}
		for _, b := range c.Accounts {
			if b.AccountID == a.BankLink.ExternalAccountID && strings.TrimSpace(b.LastFour) != "" {
				digits = strings.TrimSpace(b.LastFour)
			}
		}
	}
	switch {
	case institution != "" && digits != "":
		return phrase("bankfeed.linkedToDigits", institution, digits)
	case institution != "":
		return phrase("bankfeed.linkedTo", institution)
	case digits != "":
		return phrase("bankfeed.linkedToBankDigits", digits)
	default:
		return phrase("bankfeed.linkedToBank")
	}
}

// ImportSummary adds up what one bank feed pass brought.
type ImportSummary struct {
	Added, Categorized int
	// Unlinked counts the distinct bank accounts in the pass that no CashFlux
	// account is linked to.
	Unlinked int
}

// Summarize adds up the results of one pass's inbox items.
func Summarize(results []appstate.BankImportResult) ImportSummary {
	var s ImportSummary
	unlinked := map[string]bool{}
	for _, r := range results {
		s.Added += r.Added()
		s.Categorized += r.Categorized()
		for _, u := range r.Unlinked {
			unlinked[u.AccountID] = true
		}
	}
	s.Unlinked = len(unlinked)
	return s
}

// ImportNotice is the toast after a pass.
type ImportNotice struct {
	Text Phrase
	// Unlinked mentions bank accounts still waiting for a CashFlux account;
	// the toast then links to Settings → Bank connections.
	Unlinked Phrase
}

// Notice is the toast for the pass; ok is false when it brought no new rows,
// so a quiet pass never interrupts anyone.
func (s ImportSummary) Notice() (ImportNotice, bool) {
	if s.Added <= 0 {
		return ImportNotice{}, false
	}
	var n ImportNotice
	switch {
	case s.Added == 1 && s.Categorized > 0:
		n.Text = phrase("bankfeed.noticeOneSorted")
	case s.Added == 1:
		n.Text = phrase("bankfeed.noticeOne")
	case s.Categorized > 0:
		n.Text = phrase("bankfeed.noticeManySorted", s.Added, s.Categorized)
	default:
		n.Text = phrase("bankfeed.noticeMany", s.Added)
	}
	switch {
	case s.Unlinked == 1:
		n.Unlinked = phrase("bankfeed.noticeUnlinkedOne")
	case s.Unlinked > 1:
		n.Unlinked = phrase("bankfeed.noticeUnlinkedMany", s.Unlinked)
	}
	return n, true
}

// DriftNote is a calm note that the bank's balance and CashFlux's differ.
type DriftNote struct {
	AccountID   string
	AccountName string
	// Bank and CashFlux are the two balances as the person reads them: for a
	// debt (Owed), the amount owed.
	Bank, CashFlux money.Money
	Owed           bool
}

// Text is the note: "Visa: the bank says $1,200.00; CashFlux shows $1,150.00."
func (n DriftNote) Text(format func(money.Money) string) Phrase {
	key := "bankfeed.drift"
	if n.Owed {
		key = "bankfeed.driftOwed"
	}
	return phrase(key, n.AccountName, format(n.Bank), format(n.CashFlux))
}

// DriftNotes lists the accounts whose posted balance differs from the bank's
// after a pass. It must run right after the pass, against the data the pass
// left: CashFlux's balance is the opening balance plus the posted rows, and the
// bank's is that minus the drift the import measured. A later result for the
// same account replaces an earlier one. Nothing is changed automatically.
func DriftNotes(results []appstate.BankImportResult, accounts []domain.Account, txns []domain.Transaction) []DriftNote {
	byID := map[string]domain.Account{}
	for _, a := range accounts {
		byID[a.ID] = a
	}
	latest := map[string]appstate.BankAccountImport{}
	var order []string
	for _, r := range results {
		for _, ai := range r.Accounts {
			if _, ok := latest[ai.AccountID]; !ok {
				order = append(order, ai.AccountID)
			}
			latest[ai.AccountID] = ai
		}
	}
	var out []DriftNote
	for _, id := range order {
		ai := latest[id]
		acc, ok := byID[id]
		if !ok || !ai.HasDrift || ai.Drift == 0 {
			continue
		}
		posted, err := bankfeed.PostedSum(acc, txns)
		if err != nil {
			continue
		}
		cash := acc.OpeningBalance.Amount + posted
		bank := cash - ai.Drift
		note := DriftNote{AccountID: acc.ID, AccountName: acc.Name}
		if acc.IsLiability() {
			note.Owed = true
			if acc.WithLiabilitySign().LiabilitySign == domain.LiabilityNegativeOwed {
				cash, bank = -cash, -bank
			}
		}
		note.CashFlux = money.New(cash, acc.Currency)
		note.Bank = money.New(bank, acc.Currency)
		out = append(out, note)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].AccountName < out[j].AccountName })
	return out
}

// MergeDrift keeps the balance notes up to date across passes: the accounts a
// pass covered take that pass's notes (none when they now agree), and every
// other account keeps its earlier note.
func MergeDrift(prev, fresh []DriftNote, results []appstate.BankImportResult) []DriftNote {
	covered := map[string]bool{}
	for _, r := range results {
		for _, ai := range r.Accounts {
			covered[ai.AccountID] = true
		}
	}
	var out []DriftNote
	for _, n := range prev {
		if !covered[n.AccountID] {
			out = append(out, n)
		}
	}
	out = append(out, fresh...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].AccountName < out[j].AccountName })
	return out
}

// MergeUnlinked keeps the bank accounts the imports reported as unlinked: the
// bank logins a pass covered take that pass's list, and every other login
// keeps its earlier one. Duplicates are dropped.
func MergeUnlinked(prev []bankfeed.BankAccountSnapshot, results []appstate.BankImportResult) []bankfeed.BankAccountSnapshot {
	covered := map[string]bool{}
	for _, r := range results {
		covered[r.EnrollmentID] = true
	}
	seen := map[string]bool{}
	var out []bankfeed.BankAccountSnapshot
	keep := func(a bankfeed.BankAccountSnapshot) {
		if a.AccountID == "" || seen[a.AccountID] {
			return
		}
		seen[a.AccountID] = true
		out = append(out, a)
	}
	for _, a := range prev {
		if !covered[a.EnrollmentID] {
			keep(a)
		}
	}
	for _, r := range results {
		for _, a := range r.Unlinked {
			if a.EnrollmentID == "" {
				a.EnrollmentID = r.EnrollmentID
			}
			keep(a)
		}
	}
	return out
}
