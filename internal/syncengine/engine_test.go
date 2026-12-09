// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncstate"
)

type unreadableOutboxState struct{ StateStore }

func (unreadableOutboxState) LoadOutbox() ([]OutboxEntry, error) {
	return nil, errors.New("queue cannot be read")
}

func TestUnreadableQueueStopsSyncAndPreservesPendingStatus(t *testing.T) {
	server := newMemBlobSyncServer()
	engine, err := New(Config{Scope: testScope, DeviceID: "device"}, server, &fakeCipher{}, newSQLiteLocalAdapter(t), unreadableOutboxState{newMemStateStore()})
	if err != nil {
		t.Fatal(err)
	}
	engine.setStatus(StatusSnapshot{Phase: syncstate.PhaseSyncing, Pending: 453}, true)
	if err := engine.SyncOnce(context.Background()); err == nil {
		t.Fatal("unreadable queue was accepted")
	}
	status := engine.Status()
	if status.Phase != syncstate.PhaseError || status.Pending != 453 || status.Message != "queue cannot be read" {
		t.Fatalf("status = %+v", status)
	}
	if server.head[testScope.WorkspaceID] != 0 {
		t.Fatal("sync published changes despite unreadable state")
	}
}

type offlineBlockingTransport struct {
	Transport
	started chan struct{}
}

func (t *offlineBlockingTransport) ListChanges(ctx context.Context, _ backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	close(t.started)
	<-ctx.Done()
	return backendrpc.ListChangesResponse{}, ctx.Err()
}

type reconnectRaceTransport struct {
	Transport
	started, release, retried chan struct{}
	calls                     int
}

func (t *reconnectRaceTransport) ListChanges(ctx context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	t.calls++
	n := t.calls
	if n == 1 {
		close(t.started)
		<-ctx.Done()
		<-t.release
		return backendrpc.ListChangesResponse{}, ctx.Err()
	}
	if n == 2 {
		close(t.retried)
	}
	return t.Transport.ListChanges(ctx, req)
}

func TestReconnectDuringCancellationRunsPendingSync(t *testing.T) {
	transport := &reconnectRaceTransport{Transport: newMemBlobSyncServer(), started: make(chan struct{}), release: make(chan struct{}), retried: make(chan struct{})}
	engine, err := New(Config{Scope: testScope, DeviceID: "device"}, transport, &fakeCipher{}, newSQLiteLocalAdapter(t), newMemStateStore())
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- engine.RequestSync(context.Background()) }()
	select {
	case <-transport.started:
	case <-time.After(5 * time.Second):
		t.Fatal("sync did not start")
	}
	engine.NotifyOffline()
	engine.NotifyOnline()
	if err := engine.RequestSync(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(transport.release)
	select {
	case <-transport.retried:
	case <-time.After(5 * time.Second):
		t.Fatal("reconnect request was lost")
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestOfflineCancelsInFlightSyncSoEditsCanQueue(t *testing.T) {
	state, local := newMemStateStore(), newSQLiteLocalAdapter(t)
	transport := &offlineBlockingTransport{Transport: newMemBlobSyncServer(), started: make(chan struct{})}
	engine, err := New(Config{Scope: testScope, DeviceID: "device"}, transport, &fakeCipher{}, local, state)
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() { finished <- engine.RequestSync(context.Background()) }()
	select {
	case <-transport.started:
	case <-time.After(5 * time.Second):
		t.Fatal("sync did not start")
	}
	engine.NotifyOffline()
	queued := make(chan error, 1)
	go func() {
		queued <- engine.EnqueueRecords("offline-edit", []store.RecordChange{{Table: "transactions", ID: "new", After: []byte(`{"id":"new"}`)}})
	}()
	select {
	case err := <-queued:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("offline edit blocked behind network sync")
	}
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("sync error = %v", err)
	}
	outbox, err := state.LoadOutbox()
	if err != nil || len(outbox) != 1 || outbox[0].ChangeID != "offline-edit" {
		t.Fatalf("offline edit was not retained: %+v %v", outbox, err)
	}
	if engine.Status().Phase != syncstate.PhaseOffline {
		t.Fatalf("status = %s", engine.Status().Phase)
	}
}

func TestOutboxNeverOverwritesNewerEditOnFailure(t *testing.T) {
	outbox := []OutboxEntry{
		{ChangeID: "h1", ServerID: "s", AccountID: "a", WorkspaceID: "w", Kind: BatchKindRecords, Changes: []store.RecordChange{{Table: "transactions", ID: "1", After: []byte(`{"id":"1"}`)}}},
	}
	outbox = EnqueueOutbox(outbox, OutboxEntry{
		ChangeID: "h2", ServerID: "s", AccountID: "a", WorkspaceID: "w", Kind: BatchKindRecords, Changes: []store.RecordChange{{Table: "transactions", ID: "2", After: []byte(`{"id":"2"}`)}},
	})
	outbox = MarkOutboxAttempt(outbox, map[string]bool{"h1": true}, "timeout")
	if len(outbox) != 2 || outbox[0].Attempts != 1 || outbox[1].ChangeID != "h2" || outbox[1].Attempts != 0 {
		t.Fatalf("outbox corrupted after h1 failure: %+v", outbox)
	}
	outbox = RemoveOutboxByIDs(outbox, map[string]bool{"h1": true})
	if len(outbox) != 1 || outbox[0].ChangeID != "h2" {
		t.Fatalf("outbox corrupted after h1 ack: %+v", outbox)
	}
}

func TestDetectLogTruncation(t *testing.T) {
	cases := []struct {
		name    string
		since   int64
		head    int64
		changes []backendrpc.BlobChange
		want    bool
	}{
		{"caught up", 5, 5, nil, false},
		{"contiguous next", 5, 7, []backendrpc.BlobChange{{Seq: 6}, {Seq: 7}}, false},
		{"gap after since", 2, 7, []backendrpc.BlobChange{{Seq: 5}, {Seq: 6}}, true},
		{"empty page while behind head", 2, 7, nil, true},
		{"fresh device contiguous from 1", 0, 2, []backendrpc.BlobChange{{Seq: 1}, {Seq: 2}}, false},
		{"fresh device seq 1 pruned", 0, 5, []backendrpc.BlobChange{{Seq: 3}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectLogTruncation(tc.since, tc.head, tc.changes); got != tc.want {
				t.Fatalf("DetectLogTruncation(%d, %d, %v) = %v, want %v", tc.since, tc.head, tc.changes, got, tc.want)
			}
		})
	}
}
