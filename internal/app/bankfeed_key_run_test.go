// SPDX-License-Identifier: MIT

package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
)

// keyDevice is one device running bank feed passes; its hooks stand in for sync.
type keyDevice struct {
	app            *appstate.App
	keys           bankKeyMemory
	scope          conflictcheckpoint.Scope
	calls          []string
	synced, pushed func() error
}

func (d *keyDevice) run(srv *fakeBankServer) bankFeedRun {
	srv.calls = &d.calls
	hook := func(name string, f *func() error) func(context.Context) error {
		return func(context.Context) error {
			d.calls = append(d.calls, name)
			if *f != nil {
				return (*f)()
			}
			return nil
		}
	}
	return bankFeedRun{server: srv, ledger: d.app, workspace: backendrpc.BankWorkspace{Workspace: "ws"}, sealOwner: "owner",
		synced: hook("synced", &d.synced), pushed: hook("pushed", &d.pushed),
		saved: func(context.Context) error { return nil }, keys: &d.keys, scope: d.scope, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func newKeyPair(t *testing.T) bankfeed.InboxKeyPair {
	t.Helper()
	pair, err := bankfeed.GenerateInboxKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	return pair
}

func export(t *testing.T, a *appstate.App) []byte {
	t.Helper()
	data, err := a.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestBankFeedRunRegistersItsKeyOnce(t *testing.T) {
	srv := &fakeBankServer{enabled: true, sealOwner: "owner"}
	d := &keyDevice{app: bankRunApp(t)}
	for range 2 {
		out, err := d.run(srv).run(context.Background())
		if err != nil || out.Key != bankKeyFine {
			t.Fatalf("pass = %+v, %v", out, err)
		}
	}
	if srv.setKeys != 1 {
		t.Fatalf("key registered %d times, want once", srv.setKeys)
	}
}

// TestBankFeedRunStopsAtAKeyItDoesNotHold covers an older backup or a planted
// key: every pass stops before the inbox and leaves the data alone.
func TestBankFeedRunStopsAtAKeyItDoesNotHold(t *testing.T) {
	foreign := newKeyPair(t)
	for _, ownKey := range []bool{false, true} {
		srv := &fakeBankServer{enabled: true, sealOwner: "owner", key: foreign.Public, items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}}
		d := &keyDevice{app: bankRunApp(t)}
		if ownKey {
			if _, err := d.app.EnsureBankInboxKey(nil); err != nil {
				t.Fatal(err)
			}
		}
		before := export(t, d.app)
		backfills := &bankBackfills{}
		backfills.add("enr_1")
		for range 3 {
			run := d.run(srv)
			run.backfills = backfills
			out, err := run.run(context.Background())
			if err != nil || out.Key != bankKeyNotHeld || len(out.Imports) != 0 {
				t.Fatalf("pass = %+v, %v", out, err)
			}
		}
		want := []string{"status", "synced", "status", "synced", "status", "synced"}
		if !reflect.DeepEqual(d.calls, want) {
			t.Fatalf("calls = %v, want %v", d.calls, want)
		}
		if !bytes.Equal(srv.key, foreign.Public) || !reflect.DeepEqual(datasetKV(t, before), datasetKV(t, export(t, d.app))) {
			t.Fatal("a stopped pass changed the server's key or the data")
		}
		// Nor can this device link or repair a bank.
		if _, err := d.run(srv).linkKey(context.Background()); !errors.Is(err, appstate.ErrBankInboxKeyNotHeld) {
			t.Fatalf("linkKey = %v", err)
		}
		if srv.setKeys != 0 {
			t.Fatal("a key was registered")
		}
	}
}

// datasetKV reads the inbox key a dataset holds, whatever else its export stamps.
func datasetKV(t *testing.T, data []byte) []byte {
	t.Helper()
	a, err := appstate.New(io.Discard, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ImportJSON(data); err != nil {
		t.Fatal(err)
	}
	pair, _ := a.BankInboxKey()
	return pair.Public
}

func TestBankFeedRunPutsTheKeyBackAfterARestore(t *testing.T) {
	d := &keyDevice{app: bankRunApp(t)}
	older := export(t, d.app)
	srv := &fakeBankServer{enabled: true, sealOwner: "owner", items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}}
	if _, err := d.run(srv).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.app.ImportJSON(older); err != nil {
		t.Fatal(err)
	}
	if _, ok := d.app.BankInboxKey(); ok {
		t.Fatal("setup: the older backup should not hold the key")
	}
	out, err := d.run(srv).run(context.Background())
	pair, ok := d.app.BankInboxKey()
	if err != nil || out.Key != bankKeyFine || !ok || !bytes.Equal(pair.Public, srv.key) || srv.setKeys != 1 {
		t.Fatalf("after the restore = %+v, %v (key held %t)", out, err, ok)
	}
	// The memory only ever answers for the registered key.
	d.keys.forget()
	if err := d.app.ImportJSON(older); err != nil {
		t.Fatal(err)
	}
	if out, _ := d.run(srv).run(context.Background()); out.Key != bankKeyNotHeld {
		t.Fatalf("with nothing remembered: %+v", out)
	}
}

// TestBankFeedKeyMemoryStaysInItsWorkspace opens another workspace whose server
// names the first one's public key, as its owner could arrange.
func TestBankFeedKeyMemoryStaysInItsWorkspace(t *testing.T) {
	home := conflictcheckpoint.Scope{ServerID: "server", AccountID: "me", WorkspaceID: "home"}
	d := &keyDevice{app: bankRunApp(t), scope: home}
	srv := &fakeBankServer{enabled: true, sealOwner: "owner"}
	if _, err := d.run(srv).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, other := range []conflictcheckpoint.Scope{
		{ServerID: "server", AccountID: "me", WorkspaceID: "shared"},
		{ServerID: "server", AccountID: "someone else", WorkspaceID: "home"},
		{ServerID: "another server", AccountID: "me", WorkspaceID: "home"},
	} {
		d.app, d.scope = bankRunApp(t), other
		out, err := d.run(srv).run(context.Background())
		if err != nil || out.Key != bankKeyNotHeld {
			t.Fatalf("%+v: pass = %+v, %v", other, out, err)
		}
		if _, ok := d.app.BankInboxKey(); ok {
			t.Fatalf("%+v was given the private key of %+v", other, home)
		}
	}
}

// TestBankFeedDevicesRacingToRegisterAgree has two devices that each made a key
// before syncing. B registers while A is about to: A takes B's key.
func TestBankFeedDevicesRacingToRegisterAgree(t *testing.T) {
	a, b := &keyDevice{app: bankRunApp(t)}, &keyDevice{app: bankRunApp(t)}
	keyB, err := b.app.EnsureBankInboxKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.app.EnsureBankInboxKey(nil); err != nil {
		t.Fatal(err)
	}
	srv := &fakeBankServer{enabled: true, sealOwner: "owner"}
	bPushed := false
	srv.onSetKey = func() { srv.key, bPushed = keyB.Public, true }
	a.synced = func() error {
		if bPushed {
			return a.app.RestoreBankInboxKey(keyB) // sync brings B's record
		}
		return nil
	}
	out, err := a.run(srv).run(context.Background())
	got, _ := a.app.BankInboxKey()
	if err != nil || out.Key != bankKeyFine || !bytes.Equal(got.Private, keyB.Private) || !bytes.Equal(srv.key, keyB.Public) {
		t.Fatalf("pass = %+v, %v; want B's key on both sides", out, err)
	}
}

func TestBankFeedLinkKey(t *testing.T) {
	foreign := newKeyPair(t).Public
	t.Run("first bank", func(t *testing.T) {
		srv := &fakeBankServer{enabled: true, noBanks: true}
		d := &keyDevice{app: bankRunApp(t)}
		key, err := d.run(srv).linkKey(context.Background())
		if err != nil || !bytes.Equal(key, srv.key) {
			t.Fatalf("linkKey = %x, %v", key, err)
		}
		if push, set := slices.Index(d.calls, "pushed"), slices.Index(d.calls, "setkey"); push < 0 || push > set {
			t.Fatalf("calls = %v, want the key pushed before it is registered", d.calls)
		}
	})
	t.Run("replaces a planted key nothing was sealed to", func(t *testing.T) {
		srv := &fakeBankServer{enabled: true, noBanks: true, key: foreign}
		d := &keyDevice{app: bankRunApp(t)}
		key, err := d.run(srv).linkKey(context.Background())
		mine, _ := d.app.BankInboxKey()
		if err != nil || !bytes.Equal(key, mine.Public) || !bytes.Equal(srv.key, mine.Public) {
			t.Fatalf("linkKey = %x, %v", key, err)
		}
	})
	t.Run("not synced", func(t *testing.T) {
		offline := errors.New("offline")
		srv := &fakeBankServer{enabled: true, noBanks: true}
		d := &keyDevice{app: bankRunApp(t), synced: func() error { return offline }}
		if _, err := d.run(srv).linkKey(context.Background()); !errors.Is(err, offline) || srv.setKeys != 0 {
			t.Fatalf("err = %v", err)
		}
		if _, ok := d.app.BankInboxKey(); ok {
			t.Fatal("a device that has not synced made a key")
		}
	})
}

// TestBankFeedRecoveryCode follows a lost key to the end: the code names a key
// the data holds, and once the operator registers it the feed resumes.
func TestBankFeedRecoveryCode(t *testing.T) {
	srv := &fakeBankServer{enabled: true, sealOwner: "owner", key: newKeyPair(t).Public, items: []bankfeed.InboxPayload{bankRunItem("acc_chk")}}
	d := &keyDevice{app: bankRunApp(t)}
	code, err := d.run(srv).recoveryCode(context.Background())
	if err != nil || !reflect.DeepEqual(d.calls, []string{"synced", "pushed"}) {
		t.Fatalf("recoveryCode: %v, calls %v", err, d.calls)
	}
	if again, err := d.run(srv).recoveryCode(context.Background()); err != nil || again != code {
		t.Fatalf("asked again: %q, %v; want the same code", again, err)
	}
	if out, _ := d.run(srv).run(context.Background()); out.Key != bankKeyNotHeld {
		t.Fatalf("before the operator acts: %+v", out)
	}
	if srv.key, err = bankfeed.ParseKeyCode(code); err != nil {
		t.Fatal(err)
	}
	if out, err := d.run(srv).run(context.Background()); err != nil || out.Key != bankKeyFine || len(out.Imports) != 1 {
		t.Fatalf("after the operator acts: %+v, %v", out, err)
	}
}
