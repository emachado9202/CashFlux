// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
)

// fakeBankServer seals its waiting items to the registered key and, like the
// real server, refuses another key while a bank is connected.
type fakeBankServer struct {
	enabled bool
	noBanks bool
	key     []byte
	// onSetKey runs before a key is registered, for another device's move.
	onSetKey   func()
	items      []bankfeed.InboxPayload
	setKeys    int
	acked      []int64
	sealOwner  string
	refreshErr error
	calls      *[]string
}

func (f *fakeBankServer) RefreshNow(_ context.Context, req backendrpc.RefreshBankNowRequest) (backendrpc.RefreshBankNowResponse, error) {
	if req.FullHistory {
		*f.calls = append(*f.calls, "backfill:"+req.EnrollmentID)
	} else {
		*f.calls = append(*f.calls, "refresh")
	}
	return backendrpc.RefreshBankNowResponse{Fetched: 1}, f.refreshErr
}

func (f *fakeBankServer) Status(context.Context, backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error) {
	*f.calls = append(*f.calls, "status")
	resp := backendrpc.BankFeedStatusResponse{Enabled: f.enabled, HasInboxKey: f.key != nil, InboxPublicKey: f.key}
	if f.enabled && !f.noBanks {
		resp.Connections = []backendrpc.BankConnection{{EnrollmentID: "enr_1", Status: backendrpc.BankConnectionActive}}
	}
	return resp, nil
}

func (f *fakeBankServer) SetInboxKey(_ context.Context, req backendrpc.SetBankInboxKeyRequest) (backendrpc.SetBankInboxKeyResponse, error) {
	*f.calls = append(*f.calls, "setkey")
	if hook := f.onSetKey; hook != nil {
		f.onSetKey = nil
		hook()
	}
	if f.key != nil && !f.noBanks && !bytes.Equal(f.key, req.PublicKey) {
		return backendrpc.SetBankInboxKeyResponse{}, &rpcprotocol.Error{Code: "FailedPrecondition", Reason: backendrpc.BankErrKeyMismatch}
	}
	f.key, f.setKeys = req.PublicKey, f.setKeys+1
	return backendrpc.SetBankInboxKeyResponse{}, nil
}

func (f *fakeBankServer) PullInbox(_ context.Context, req backendrpc.PullBankInboxRequest) (backendrpc.PullBankInboxResponse, error) {
	*f.calls = append(*f.calls, "pull")
	var resp backendrpc.PullBankInboxResponse
	acked := map[int64]bool{}
	for _, id := range f.acked {
		acked[id] = true
	}
	for i, p := range f.items {
		id := int64(i + 1)
		if acked[id] {
			// The server deletes what was acknowledged.
			continue
		}
		enc, ct, err := bankfeed.SealInbox(f.key, f.sealOwner, req.Workspace, p)
		if err != nil {
			return resp, err
		}
		resp.Items = append(resp.Items, backendrpc.BankInboxItem{ID: id, EnrollmentID: p.EnrollmentID, Seq: p.Seq, Full: p.Full,
			Encapsulated: enc, Ciphertext: ct})
	}
	return resp, nil
}

func (f *fakeBankServer) AckInbox(_ context.Context, req backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error) {
	*f.calls = append(*f.calls, "ack")
	f.acked = append(f.acked, req.IDs...)
	return backendrpc.AckBankInboxResponse{Acked: len(req.IDs)}, nil
}

func bankRunApp(t *testing.T) *appstate.App {
	t.Helper()
	a, err := appstate.New(io.Discard, false)
	if err != nil {
		t.Fatal(err)
	}
	link := domain.BankLink{Provider: domain.BankProviderPlaid, EnrollmentID: "enr_1", ExternalAccountID: "acc_chk", LinkedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	if err := a.PutAccount(domain.Account{ID: "chk", Name: "Checking", OwnerID: "m1", Scope: domain.ScopeIndividual,
		Class: domain.ClassAsset, Type: domain.TypeChecking, Currency: "USD", OpeningBalance: money.New(0, "USD"), BankLink: &link}); err != nil {
		t.Fatal(err)
	}
	return a
}

func bankRunItem(accountID string) bankfeed.InboxPayload {
	return bankfeed.InboxPayload{Version: bankfeed.InboxVersion, EnrollmentID: "enr_1", Seq: 1, Full: true,
		FetchedAt: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC),
		Accounts: []bankfeed.BankAccountSnapshot{{AccountID: accountID, Type: "depository", Subtype: "checking",
			Balances: bankfeed.PlaidBalances{ISOCurrencyCode: "USD"}}},
		Added: []bankfeed.PlaidTransaction{{TransactionID: "txn_1", AccountID: accountID, Amount: "4.50", ISOCurrencyCode: "USD",
			Date: "2026-12-05", Name: "COFFEE"}}}
}

func TestBankFeedRun(t *testing.T) {
	pushFailed := errors.New("offline")
	cases := []struct {
		name    string
		enabled bool
		// registered starts with the household's key already on the server.
		registered bool
		items      []bankfeed.InboxPayload
		sealOwner  string
		pushErr    error
		wantCalls  []string
		wantAcked  []int64
		wantRows   int
		wantErr    bool
	}{
		{name: "switched off", enabled: false, wantCalls: []string{"status"}},
		{name: "imports, pushes, then acknowledges", enabled: true, items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}, sealOwner: "owner",
			wantCalls: []string{"status", "synced", "pushed", "setkey", "refresh", "pull", "pushed", "ack"}, wantAcked: []int64{1}, wantRows: 1},
		{name: "registers no key that has not reached the server", enabled: true, items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}, sealOwner: "owner",
			pushErr: pushFailed, wantCalls: []string{"status", "synced", "pushed"}, wantErr: true},
		{name: "keeps the item when the push fails", enabled: true, registered: true, items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}, sealOwner: "owner",
			pushErr: pushFailed, wantCalls: []string{"status", "synced", "pull", "pushed"}, wantRows: 1, wantErr: true},
		{name: "keeps an item that fed no linked account", enabled: true, items: []bankfeed.InboxPayload{bankRunItem("acc_unlinked")}, sealOwner: "owner",
			wantCalls: []string{"status", "synced", "pushed", "setkey", "refresh", "pull"}},
		{name: "skips an item sealed to another workspace", enabled: true, items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}, sealOwner: "stranger",
			wantCalls: []string{"status", "synced", "pushed", "setkey", "refresh", "pull"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var calls []string
			srv := &fakeBankServer{enabled: c.enabled, items: c.items, sealOwner: c.sealOwner, calls: &calls}
			ledger := bankRunApp(t)
			if c.registered {
				key, err := ledger.EnsureBankInboxKey(nil)
				if err != nil {
					t.Fatal(err)
				}
				srv.key = key.Public
			}
			run := bankFeedRun{server: srv, ledger: ledger, workspace: backendrpc.BankWorkspace{Workspace: "ws"}, sealOwner: "owner",
				synced: func(context.Context) error { calls = append(calls, "synced"); return nil },
				saved:  func(context.Context) error { return nil },
				pushed: func(context.Context) error { calls = append(calls, "pushed"); return c.pushErr },
				log:    slog.New(slog.NewTextHandler(io.Discard, nil))}
			out, err := run.run(context.Background())
			if (err != nil) != c.wantErr {
				t.Fatalf("err = %v", err)
			}
			if !reflect.DeepEqual(calls, c.wantCalls) {
				t.Fatalf("calls = %v, want %v", calls, c.wantCalls)
			}
			if !reflect.DeepEqual(srv.acked, c.wantAcked) || out.Acked != len(c.wantAcked) {
				t.Fatalf("acked = %v, want %v", srv.acked, c.wantAcked)
			}
			if got := len(ledger.Transactions()); got != c.wantRows {
				t.Fatalf("rows = %d, want %d", got, c.wantRows)
			}
		})
	}
}

func TestBankFeedRunRetriesAHistoryRefetchUntilTheServerTakesIt(t *testing.T) {
	var calls []string
	srv := &fakeBankServer{enabled: true, key: nil, calls: &calls, refreshErr: errors.New("throttled")}
	backfills := &bankBackfills{}
	backfills.add("enr_1")
	run := bankFeedRun{server: srv, ledger: bankRunApp(t), workspace: backendrpc.BankWorkspace{Workspace: "ws"}, sealOwner: "owner",
		synced: func(context.Context) error { return nil },
		saved:  func(context.Context) error { return nil }, pushed: func(context.Context) error { return nil },
		backfills: backfills, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := run.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(backfills.list(), []string{"enr_1"}) {
		t.Fatal("a failed refetch was forgotten")
	}
	srv.refreshErr = nil
	calls = nil
	if _, err := run.run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(backfills.list()) != 0 || !reflect.DeepEqual(calls, []string{"status", "backfill:enr_1", "pull"}) {
		t.Fatalf("calls = %v, pending = %v", calls, backfills.list())
	}
}
