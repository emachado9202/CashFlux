// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
)

// streamRow is a Plaid row on the checking account; amount is as the household
// sees it (negative for money out), so Plaid's own sign is the opposite.
func streamRow(id, amount string, day int, pending bool, name string) bankfeed.PlaidTransaction {
	plaid := "-" + amount
	if strings.HasPrefix(amount, "-") {
		plaid = strings.TrimPrefix(amount, "-")
	}
	return bankfeed.PlaidTransaction{TransactionID: id, AccountID: "acc_chk", Amount: json.Number(plaid), ISOCurrencyCode: "USD",
		Date: time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC).Format(time.DateOnly), Name: name, Pending: pending}
}

// streamItem is an item of login enr_1's stream on the checking account.
func streamItem(seq int64, full bool, added []bankfeed.PlaidTransaction, removed ...string) bankfeed.InboxPayload {
	p := bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", Seq: seq, Full: full,
		FetchedAt: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
		Accounts: []bankfeed.BankAccountSnapshot{{AccountID: "acc_chk", Type: "depository", Subtype: "checking",
			Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}}},
		Added: added}
	for _, id := range removed {
		p.Removed = append(p.Removed, bankfeed.RemovedTransaction{TransactionID: id, AccountID: "acc_chk"})
	}
	return p
}

// streamDevice is one device of a household running bank feed passes against
// a shared fake server.
type streamDevice struct {
	app   *appstate.App
	calls []string
	gaps  bankGapRequests
	now   time.Time
}

func (d *streamDevice) pass(t *testing.T, srv *fakeBankServer, syncErr error) bankFeedOutcome {
	t.Helper()
	srv.calls = &d.calls
	run := bankFeedRun{server: srv, ledger: d.app, workspace: backendrpc.BankWorkspace{Workspace: "ws"}, sealOwner: "owner",
		synced: func(context.Context) error { d.calls = append(d.calls, "synced"); return syncErr },
		saved:  func(context.Context) error { return nil },
		pushed: func(context.Context) error { d.calls = append(d.calls, "pushed"); return nil },
		gaps:   &d.gaps, now: func() time.Time { return d.now },
		log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	out, err := run.run(context.Background())
	if err != nil && syncErr == nil {
		t.Fatalf("pass: %v", err)
	}
	return out
}

func rowIDs(a *appstate.App) []string {
	var out []string
	for _, txn := range a.Transactions() {
		out = append(out, txn.ID)
	}
	sort.Strings(out)
	return out
}

func position(t *testing.T, a *appstate.App) bankfeed.StreamPosition {
	t.Helper()
	pos, err := a.BankStreamPosition("enr_1")
	if err != nil {
		t.Fatal(err)
	}
	return pos
}

// syncFrom copies one device's dataset onto another, as a finished sync would.
func syncFrom(t *testing.T, from, to *appstate.App) {
	t.Helper()
	data, err := from.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := to.ImportJSON(data); err != nil {
		t.Fatal(err)
	}
}

func newStreamServer(items ...bankfeed.InboxPayload) *fakeBankServer {
	return &fakeBankServer{enabled: true, sealOwner: "owner", items: items}
}

func TestBankStreamAppliesItemsInOrderAndRecordsThePosition(t *testing.T) {
	srv := newStreamServer(
		streamItem(1, true, []bankfeed.PlaidTransaction{streamRow("t1", "-4.50", 5, false, "COFFEE")}),
		streamItem(2, false, []bankfeed.PlaidTransaction{streamRow("t2", "-9.00", 6, false, "LUNCH")}),
		streamItem(3, false, nil, "t1"),
	)
	d := &streamDevice{app: bankRunApp(t)}
	out := d.pass(t, srv, nil)
	if len(out.Imports) != 3 || out.Acked != 3 {
		t.Fatalf("imports = %d, acked = %d", len(out.Imports), out.Acked)
	}
	if got := rowIDs(d.app); !reflect.DeepEqual(got, []string{"bank-plaid-t2"}) {
		t.Fatalf("rows = %v", got)
	}
	if pos := position(t, d.app); pos != (bankfeed.StreamPosition{Seq: 3, Known: true}) {
		t.Fatalf("position = %+v", pos)
	}
}

func TestBankStreamSkipsAndAcknowledgesItemsAlreadyApplied(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t)}
	// Another device applied up to 2 and pushed it; its items were not
	// acknowledged before it went offline.
	if err := d.app.RecordBankStreamPosition("enr_1", 2); err != nil {
		t.Fatal(err)
	}
	srv := newStreamServer(
		streamItem(1, false, []bankfeed.PlaidTransaction{streamRow("old", "-1.00", 1, false, "OLD")}),
		streamItem(2, false, []bankfeed.PlaidTransaction{streamRow("older", "-2.00", 2, false, "OLDER")}),
		streamItem(3, false, []bankfeed.PlaidTransaction{streamRow("t3", "-3.00", 3, false, "NEW")}),
	)
	out := d.pass(t, srv, nil)
	if len(out.Imports) != 1 || !reflect.DeepEqual(srv.acked, []int64{1, 2, 3}) {
		t.Fatalf("imports = %d, acked = %v", len(out.Imports), srv.acked)
	}
	if got := rowIDs(d.app); !reflect.DeepEqual(got, []string{"bank-plaid-t3"}) {
		t.Fatalf("rows = %v (skipped items must not apply)", got)
	}
	if pos := position(t, d.app); pos.Seq != 3 {
		t.Fatalf("position = %+v", pos)
	}
}

func TestBankStreamGapAsksForTheWholeHistoryOnceAndAppliesNothing(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t), now: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	if err := d.app.RecordBankStreamPosition("enr_1", 2); err != nil {
		t.Fatal(err)
	}
	srv := newStreamServer(
		streamItem(4, false, []bankfeed.PlaidTransaction{streamRow("t4", "-4.00", 4, false, "FOUR")}),
		streamItem(5, false, []bankfeed.PlaidTransaction{streamRow("t5", "-5.00", 5, false, "FIVE")}),
	)
	out := d.pass(t, srv, nil)
	if len(out.Imports) != 0 || len(srv.acked) != 0 || len(d.app.Transactions()) != 0 {
		t.Fatalf("a gap applied something: imports %d, acked %v, rows %v", len(out.Imports), srv.acked, rowIDs(d.app))
	}
	if !reflect.DeepEqual(d.calls, []string{"status", "synced", "pushed", "setkey", "refresh", "pull", "backfill:enr_1"}) {
		t.Fatalf("calls = %v", d.calls)
	}
	d.calls = nil
	d.pass(t, srv, nil)
	if !reflect.DeepEqual(d.calls, []string{"status", "synced", "pull"}) {
		t.Fatalf("the whole history was asked for again: %v", d.calls)
	}
	// The server's Full item replaces what waited; it applies and resets.
	srv.items = append(srv.items, streamItem(6, true, []bankfeed.PlaidTransaction{
		streamRow("t4", "-4.00", 4, false, "FOUR"), streamRow("t5", "-5.00", 5, false, "FIVE")}))
	srv.acked = append(srv.acked, 1, 2)
	d.calls = nil
	out = d.pass(t, srv, nil)
	if len(out.Imports) != 1 || len(d.app.Transactions()) != 2 || position(t, d.app).Seq != 6 {
		t.Fatalf("full item: imports %d, rows %v, position %+v", len(out.Imports), rowIDs(d.app), position(t, d.app))
	}
	if d.gaps.asked["enr_1"] != (time.Time{}) {
		t.Fatal("the gap was not forgotten after the full item")
	}
}

func TestBankStreamGapIsAskedAgainAfterTheRetryTime(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t), now: time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)}
	srv := newStreamServer(streamItem(9, false, []bankfeed.PlaidTransaction{streamRow("t9", "-9.00", 9, false, "NINE")}))
	d.pass(t, srv, nil)
	d.now = d.now.Add(bankGapRetry)
	d.calls = nil
	d.pass(t, srv, nil)
	if !reflect.DeepEqual(d.calls, []string{"status", "synced", "pull", "backfill:enr_1"}) {
		t.Fatalf("calls = %v", d.calls)
	}
}

func TestBankStreamFirstItemMustBeFull(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t)}
	srv := newStreamServer(streamItem(1, false, []bankfeed.PlaidTransaction{streamRow("t1", "-1.00", 1, false, "ONE")}))
	out := d.pass(t, srv, nil)
	if len(out.Imports) != 0 || len(d.app.Transactions()) != 0 || position(t, d.app).Known {
		t.Fatalf("a first change item applied: %+v", out)
	}
}

func TestBankStreamFullItemResetsAPositionAhead(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t)}
	if err := d.app.RecordBankStreamPosition("enr_1", 3); err != nil {
		t.Fatal(err)
	}
	srv := newStreamServer(
		streamItem(7, true, []bankfeed.PlaidTransaction{streamRow("t1", "-1.00", 1, false, "ONE")}),
		streamItem(8, false, []bankfeed.PlaidTransaction{streamRow("t2", "-2.00", 2, false, "TWO")}),
	)
	out := d.pass(t, srv, nil)
	if len(out.Imports) != 2 || out.Acked != 2 || position(t, d.app).Seq != 8 {
		t.Fatalf("imports %d, acked %d, position %+v", len(out.Imports), out.Acked, position(t, d.app))
	}
}

func TestBankStreamAppliesNothingWithoutAHealthySync(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t)}
	srv := newStreamServer(streamItem(1, true, []bankfeed.PlaidTransaction{streamRow("t1", "-1.00", 1, false, "ONE")}))
	out := d.pass(t, srv, errors.New("conflict held"))
	if len(out.Imports) != 0 || len(d.app.Transactions()) != 0 || !reflect.DeepEqual(d.calls, []string{"status", "synced"}) {
		t.Fatalf("calls %v, imports %d", d.calls, len(out.Imports))
	}
}

func TestBankStreamItemFeedingNoLinkedAccountIsNotRecorded(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t)}
	item := streamItem(1, true, nil)
	item.Accounts[0].AccountID = "acc_unlinked"
	srv := newStreamServer(item)
	d.pass(t, srv, nil)
	if len(srv.acked) != 0 || position(t, d.app).Known {
		t.Fatalf("acked %v, position %+v", srv.acked, position(t, d.app))
	}
}

// Device A applies item 1 and acknowledges it once pushed; device B syncs and
// applies item 2, which removes a row and posts a pending one. After the
// devices merge, the removed row is gone on both, the posted row kept the
// category set on A, and nothing was applied twice.
func TestBankStreamAcrossTwoDevicesLeavesNoGhostRow(t *testing.T) {
	pending := streamRow("p1", "-20.00", 5, true, "CAFE ROMA")
	srv := newStreamServer(streamItem(1, true, []bankfeed.PlaidTransaction{
		streamRow("t1", "-4.50", 4, false, "COFFEE"), streamRow("gone", "-7.00", 4, false, "REFUNDED"), pending}))
	devA := &streamDevice{app: bankRunApp(t)}
	devB := &streamDevice{app: bankRunApp(t)}
	devA.pass(t, srv, nil)
	if !reflect.DeepEqual(srv.acked, []int64{1}) {
		t.Fatalf("A acked %v", srv.acked)
	}
	cat := domain.Category{ID: "cat-cafe", Name: "Cafes", Kind: domain.KindExpense}
	if err := devA.app.PutCategory(cat); err != nil {
		t.Fatal(err)
	}
	row, ok, err := devA.app.Store().GetTransaction("bank-plaid-p1")
	if err != nil || !ok {
		t.Fatalf("pending row: %v %v", ok, err)
	}
	row.CategoryID = cat.ID
	if err := devA.app.PutTransaction(row); err != nil {
		t.Fatal(err)
	}
	// A's push reaches the server; B's sync brings it.
	syncFrom(t, devA.app, devB.app)
	if position(t, devB.app).Seq != 1 {
		t.Fatalf("B did not receive A's position: %+v", position(t, devB.app))
	}
	posted := streamRow("p2", "-23.00", 6, false, "CAFE ROMA")
	posted.PendingTransactionID = "p1"
	srv.items = append(srv.items, streamItem(2, false, []bankfeed.PlaidTransaction{posted}, "gone", "p1"))
	out := devB.pass(t, srv, nil)
	if len(out.Imports) != 1 || !reflect.DeepEqual(srv.acked, []int64{1, 2}) {
		t.Fatalf("B: imports %d, acked %v", len(out.Imports), srv.acked)
	}
	syncFrom(t, devB.app, devA.app)
	want := []string{"bank-plaid-p2", "bank-plaid-t1"}
	for name, a := range map[string]*appstate.App{"A": devA.app, "B": devB.app} {
		if got := rowIDs(a); !reflect.DeepEqual(got, want) {
			t.Errorf("%s rows = %v, want %v", name, got, want)
		}
		got, ok, _ := a.Store().GetTransaction("bank-plaid-p2")
		if !ok || got.CategoryID != cat.ID || got.Pending || got.Amount != money.New(-2300, "USD") {
			t.Errorf("%s posted row = %+v", name, got)
		}
		if pos := position(t, a); pos.Seq != 2 {
			t.Errorf("%s position = %+v", name, pos)
		}
	}
	// A pass on A now finds nothing to apply.
	if out := devA.pass(t, srv, nil); len(out.Imports) != 0 {
		t.Fatalf("A applied again: %+v", out)
	}
}

func TestBankStreamAdoptsATypedRow(t *testing.T) {
	d := &streamDevice{app: bankRunApp(t)}
	typed := domain.Transaction{ID: "typed-1", AccountID: "chk", Date: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC), Payee: "PIZZA PLACE",
		Desc: "Pizza with friends", Amount: money.New(-2500, "USD"), Source: domain.TxnSourceManual}
	if err := d.app.PutTransaction(typed); err != nil {
		t.Fatal(err)
	}
	srv := newStreamServer(streamItem(1, true, []bankfeed.PlaidTransaction{streamRow("tp", "-25.00", 6, false, "PIZZA PLACE")}))
	d.pass(t, srv, nil)
	got, ok, _ := d.app.Store().GetTransaction("typed-1")
	if !ok || got.ExternalID != "tp" || len(d.app.Transactions()) != 1 {
		t.Fatalf("typed row = %+v, rows = %v", got, rowIDs(d.app))
	}
}

// Full 1 and change 2 applied, but the acknowledgement was lost: the next pass
// must not replay the Full item over the later change, which would drop and
// re-add the later row and lose what someone set on it.
func TestBankStreamNeverReplaysAFullItemAlreadyApplied(t *testing.T) {
	srv := newStreamServer(
		streamItem(1, true, []bankfeed.PlaidTransaction{streamRow("t1", "-1.00", 1, false, "ONE")}),
		streamItem(2, false, []bankfeed.PlaidTransaction{streamRow("t2", "-2.00", 9, false, "TWO")}),
	)
	d := &streamDevice{app: bankRunApp(t)}
	srv.calls = &d.calls
	failingAck := &ackFailServer{fakeBankServer: srv}
	run := bankFeedRun{server: failingAck, ledger: d.app, workspace: backendrpc.BankWorkspace{Workspace: "ws"}, sealOwner: "owner",
		synced: func(context.Context) error { return nil }, saved: func(context.Context) error { return nil },
		pushed: func(context.Context) error { return nil }, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := run.run(context.Background()); err == nil {
		t.Fatal("the lost acknowledgement was not reported")
	}
	cat := domain.Category{ID: "cat-x", Name: "Misc", Kind: domain.KindExpense}
	if err := d.app.PutCategory(cat); err != nil {
		t.Fatal(err)
	}
	row, _, _ := d.app.Store().GetTransaction("bank-plaid-t2")
	row.CategoryID = cat.ID
	if err := d.app.PutTransaction(row); err != nil {
		t.Fatal(err)
	}
	before := transactionRecords(t, d.app)
	out := d.pass(t, srv, nil)
	if len(out.Imports) != 0 || !reflect.DeepEqual(srv.acked, []int64{1, 2}) {
		t.Fatalf("imports %d, acked %v", len(out.Imports), srv.acked)
	}
	if after := transactionRecords(t, d.app); !reflect.DeepEqual(before, after) {
		t.Fatalf("records changed:\n%v\n%v", before, after)
	}
}

// ackFailServer loses every acknowledgement.
type ackFailServer struct{ *fakeBankServer }

func (ackFailServer) AckInbox(context.Context, backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error) {
	return backendrpc.AckBankInboxResponse{}, errors.New("connection lost")
}

func transactionRecords(t *testing.T, a *appstate.App) map[string]string {
	t.Helper()
	rows, err := a.Store().Records()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if r.Table == "transactions" {
			out[r.ID] = string(r.Value)
		}
	}
	return out
}
