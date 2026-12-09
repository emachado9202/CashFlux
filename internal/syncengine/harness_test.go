// SPDX-License-Identifier: MIT

package syncengine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/money"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/syncmerge"
)

var testScope = conflictcheckpoint.Scope{ServerID: "server", AccountID: "account", WorkspaceID: "workspace"}

// memBlobSyncServer simulates the v2 BlobSync server: gap-free sequences,
// ChangeID idempotency, snapshot retention and, like the git-like server, an
// append that is refused with head-moved unless the head is the expected one.
type memBlobSyncServer struct {
	mu         sync.Mutex
	changes    map[string][]backendrpc.BlobChange
	byChangeID map[string]map[string]int64
	head       map[string]int64
	snapshots  map[string]backendrpc.GetSnapshotResponse

	failAppends int
	dropReply   bool // commits on the server, then returns a transport error
	// ignoreExpectedHead behaves like a server that predates conditional
	// appends.
	ignoreExpectedHead bool
	// beforeAppend runs (unlocked) before each append is handled, so a test
	// can let another device append first.
	beforeAppend func()
	appends      int
	headMoved    int
}

func newMemBlobSyncServer() *memBlobSyncServer {
	return &memBlobSyncServer{
		changes:    map[string][]backendrpc.BlobChange{},
		byChangeID: map[string]map[string]int64{},
		head:       map[string]int64{},
		snapshots:  map[string]backendrpc.GetSnapshotResponse{},
	}
}

func (s *memBlobSyncServer) AppendChanges(_ context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	if hook := s.beforeAppend; hook != nil {
		s.beforeAppend = nil
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appends++
	if s.failAppends > 0 {
		s.failAppends--
		return backendrpc.AppendChangesResponse{}, errors.New("transient network timeout")
	}
	if s.byChangeID[req.Workspace] == nil {
		s.byChangeID[req.Workspace] = map[string]int64{}
	}
	// Mirrors the server contract: a batch whose change IDs are all in the
	// log already returns their seqs whatever the head; otherwise the head
	// check (on when RequireHead or ExpectedHead > 0) rejects the whole batch.
	known := len(req.Changes) > 0
	for _, ch := range req.Changes {
		if _, ok := s.byChangeID[req.Workspace][ch.ChangeID]; !ok {
			known = false
		}
	}
	if !known && !s.ignoreExpectedHead && (req.RequireHead || req.ExpectedHead > 0) && s.head[req.Workspace] != req.ExpectedHead {
		s.headMoved++
		return backendrpc.AppendChangesResponse{}, fmt.Errorf("rpc error: code = FailedPrecondition desc = head-moved: head=%d", s.head[req.Workspace])
	}
	seqs := make([]int64, len(req.Changes))
	for i, ch := range req.Changes {
		if existing, ok := s.byChangeID[req.Workspace][ch.ChangeID]; ok {
			seqs[i] = existing
			continue
		}
		s.head[req.Workspace]++
		seq := s.head[req.Workspace]
		ch.Seq = seq
		ch.AuthorUserID = "user-" + ch.DeviceID
		s.changes[req.Workspace] = append(s.changes[req.Workspace], ch)
		s.byChangeID[req.Workspace][ch.ChangeID] = seq
		seqs[i] = seq
	}
	if s.dropReply {
		s.dropReply = false
		return backendrpc.AppendChangesResponse{}, errors.New("connection reset after commit")
	}
	return backendrpc.AppendChangesResponse{Seqs: seqs}, nil
}

func (s *memBlobSyncServer) ListChanges(_ context.Context, req backendrpc.ListChangesRequest) (backendrpc.ListChangesResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := req.Limit
	if limit <= 0 {
		limit = 250
	}
	var out []backendrpc.BlobChange
	var sinceID string
	for _, ch := range s.changes[req.Workspace] {
		if req.Since > 0 && ch.Seq == req.Since {
			sinceID = ch.ChangeID
		}
		if ch.Seq > req.Since {
			out = append(out, ch)
			if len(out) >= limit {
				break
			}
		}
	}
	return backendrpc.ListChangesResponse{Changes: out, Head: s.head[req.Workspace], SinceChangeID: sinceID}, nil
}

func (s *memBlobSyncServer) PutSnapshot(_ context.Context, req backendrpc.PutSnapshotRequest) (backendrpc.PutSnapshotResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.snapshots[req.Workspace]
	if req.CoversSeq <= cur.CoversSeq || req.CoversSeq > s.head[req.Workspace] {
		return backendrpc.PutSnapshotResponse{Accepted: false}, nil
	}
	s.snapshots[req.Workspace] = backendrpc.GetSnapshotResponse{Found: true, CoversSeq: req.CoversSeq, Blob: append([]byte(nil), req.Blob...)}
	return backendrpc.PutSnapshotResponse{Accepted: true}, nil
}

func (s *memBlobSyncServer) GetSnapshot(_ context.Context, req backendrpc.GetSnapshotRequest) (backendrpc.GetSnapshotResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.snapshots[req.Workspace], nil
}

func (s *memBlobSyncServer) pruneBefore(ws string, keepAfterSeq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var kept []backendrpc.BlobChange
	for _, ch := range s.changes[ws] {
		if ch.Seq > keepAfterSeq {
			kept = append(kept, ch)
		}
	}
	s.changes[ws] = kept
}

// appendRaw appends a plaintext batch as an older client would (no head check).
func (s *memBlobSyncServer) appendRaw(t *testing.T, batch ChangeBatch) {
	t.Helper()
	plain, err := batch.Encode()
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := (&fakeCipher{}).Encrypt(context.Background(), plain)
	if _, err := s.AppendChanges(context.Background(), backendrpc.AppendChangesRequest{Workspace: batch.WorkspaceID, Changes: []backendrpc.BlobChange{{ChangeID: batch.ChangeID, DeviceID: batch.DeviceID, Blob: enc}}}); err != nil {
		t.Fatal(err)
	}
}

// decodedLog returns every batch in the log, decrypted.
func (s *memBlobSyncServer) decodedLog(t *testing.T, ws string) []ChangeBatch {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []ChangeBatch
	for _, ch := range s.changes[ws] {
		plain, err := (&fakeCipher{}).Decrypt(context.Background(), ch.Blob)
		if err != nil {
			t.Fatal(err)
		}
		b, err := DecodeChangeBatch(plain)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
	return out
}

type fakeCipher struct {
	readyErr error
	prefix   []byte
}

func (c *fakeCipher) Ready() error { return c.readyErr }
func (c *fakeCipher) Encrypt(_ context.Context, plain []byte) ([]byte, error) {
	if c.readyErr != nil {
		return nil, c.readyErr
	}
	p := c.prefix
	if len(p) == 0 {
		p = []byte("ENC:")
	}
	return append(append([]byte(nil), p...), plain...), nil
}
func (c *fakeCipher) Decrypt(_ context.Context, ct []byte) ([]byte, error) {
	if c.readyErr != nil {
		return nil, c.readyErr
	}
	p := c.prefix
	if len(p) == 0 {
		p = []byte("ENC:")
	}
	if !bytes.HasPrefix(ct, p) {
		return nil, ErrWrongPasscode
	}
	return append([]byte(nil), ct[len(p):]...), nil
}

// sqliteLocalAdapter is a device's local store.
type sqliteLocalAdapter struct {
	db             *store.SQLiteStore
	liveApplyCount int
	snapshotCount  int
	// beforeApply runs before a guarded apply, so a test can edit "during"
	// sync.
	beforeApply func()
}

func newSQLiteLocalAdapter(t *testing.T) *sqliteLocalAdapter {
	t.Helper()
	db, err := store.NewMemory()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return &sqliteLocalAdapter{db: db}
}

func (a *sqliteLocalAdapter) ExportRedactedJSON() ([]byte, error) { return exportJSONFromStore(a.db) }
func (a *sqliteLocalAdapter) Records() ([]store.RecordRow, error) { return a.db.Records() }
func (a *sqliteLocalAdapter) ApplyRemoteChanges(changes []store.RecordChange) error {
	if hook := a.beforeApply; hook != nil {
		a.beforeApply = nil
		hook()
	}
	a.liveApplyCount++
	return a.db.ReplayChangesIfCurrent(changes)
}
func (a *sqliteLocalAdapter) ApplyRemoteSnapshot(snapshotJSON []byte) error {
	a.snapshotCount++
	return loadJSONIntoStore(a.db, snapshotJSON)
}

type memStateStore struct {
	mu        sync.Mutex
	cursors   map[conflictcheckpoint.Scope]WorkspaceCursor
	outbox    []OutboxEntry
	bases     map[conflictcheckpoint.Scope]*BaseCopy
	conflicts map[conflictcheckpoint.Scope][]HeldConflict
	legacy    map[conflictcheckpoint.Scope]*StoredConflict
	saves     int
}

func newMemStateStore() *memStateStore {
	return &memStateStore{
		cursors:   map[conflictcheckpoint.Scope]WorkspaceCursor{},
		bases:     map[conflictcheckpoint.Scope]*BaseCopy{},
		conflicts: map[conflictcheckpoint.Scope][]HeldConflict{},
		legacy:    map[conflictcheckpoint.Scope]*StoredConflict{},
	}
}

func (m *memStateStore) LoadCursor(scope conflictcheckpoint.Scope) (WorkspaceCursor, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cursors[scope], nil
}
func (m *memStateStore) SaveCursor(c WorkspaceCursor) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cursors[c.Scope()] = c
	return nil
}
func (m *memStateStore) LoadOutbox() ([]OutboxEntry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]OutboxEntry(nil), m.outbox...), nil
}
func (m *memStateStore) SaveOutbox(entries []OutboxEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.outbox = append([]OutboxEntry(nil), entries...)
	return nil
}
func (m *memStateStore) LoadBase(scope conflictcheckpoint.Scope) (*BaseCopy, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b := m.bases[scope]
	if b == nil {
		return nil, nil
	}
	cp := *b
	cp.Records = append([]store.RecordRow(nil), b.Records...)
	return &cp, nil
}
func (m *memStateStore) LoadConflicts(scope conflictcheckpoint.Scope) ([]HeldConflict, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]HeldConflict(nil), m.conflicts[scope]...), nil
}
func (m *memStateStore) SaveSyncState(scope conflictcheckpoint.Scope, s SyncState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.saves++
	m.cursors[scope] = s.Cursor
	if s.Base != nil {
		cp := *s.Base
		m.bases[scope] = &cp
	}
	m.outbox = append([]OutboxEntry(nil), s.Outbox...)
	m.conflicts[scope] = append([]HeldConflict(nil), s.Conflicts...)
	return nil
}
func (m *memStateStore) LoadLegacyConflict(scope conflictcheckpoint.Scope) (*StoredConflict, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.legacy[scope], nil
}
func (m *memStateStore) ClearLegacyConflict(scope conflictcheckpoint.Scope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.legacy, scope)
	return nil
}

// testDevice is one device of the harness: its store, sync state and engine.
type testDevice struct {
	t      *testing.T
	name   string
	local  *sqliteLocalAdapter
	state  *memStateStore
	engine *Engine
	ids    int
}

func newDevice(t *testing.T, server Transport, name string, mods ...func(*Config)) *testDevice {
	t.Helper()
	d := &testDevice{t: t, name: name, local: newSQLiteLocalAdapter(t), state: newMemStateStore()}
	cfg := Config{
		Scope:           testScope,
		DeviceID:        name,
		PushRetryDelay:  -1,
		HasLocalDataset: func() bool { return true },
		NewID: func() string {
			d.ids++
			return fmt.Sprintf("%s-%d", name, d.ids)
		},
	}
	for _, mod := range mods {
		mod(&cfg)
	}
	engine, err := New(cfg, server, &fakeCipher{}, d.local, d.state)
	if err != nil {
		t.Fatal(err)
	}
	d.engine = engine
	return d
}

// edit runs fn against the device's store and queues what it changed, as the
// app's save callback does.
func (d *testDevice) edit(fn func(db *store.SQLiteStore) error) {
	d.t.Helper()
	changes := captureDelta(d.t, d.local.db, func() {
		if err := fn(d.local.db); err != nil {
			d.t.Fatal(err)
		}
	})
	d.ids++
	if err := d.engine.EnqueueRecords(fmt.Sprintf("%s-edit-%d", d.name, d.ids), changes); err != nil {
		d.t.Fatal(err)
	}
}

func (d *testDevice) sync() {
	d.t.Helper()
	if err := d.engine.SyncOnce(context.Background()); err != nil {
		d.t.Fatalf("%s sync: %v", d.name, err)
	}
	d.assertInvariant()
}

// rows returns the device's records keyed table/id.
func (d *testDevice) rows() map[string]string {
	d.t.Helper()
	rows, err := d.local.db.Records()
	if err != nil {
		d.t.Fatal(err)
	}
	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.Table+"/"+r.ID] = string(r.Value)
	}
	return out
}

func (d *testDevice) has(table, id string) bool {
	_, ok := d.rows()[table+"/"+id]
	return ok
}

func (d *testDevice) held() []HeldConflict {
	d.t.Helper()
	h, err := d.state.LoadConflicts(testScope)
	if err != nil {
		d.t.Fatal(err)
	}
	return h
}

func (d *testDevice) outbox() []OutboxEntry {
	out, _ := d.state.LoadOutbox()
	return OutboxForScope(out, testScope)
}

// assertInvariant checks local == base ⊕ outbox ⊕ held(ours).
func (d *testDevice) assertInvariant() {
	d.t.Helper()
	base, _ := d.state.LoadBase(testScope)
	cursor, _ := d.state.LoadCursor(testScope)
	if base != nil && base.Seq != cursor.AppliedSeq {
		d.t.Fatalf("%s: base copy at %d but cursor at %d", d.name, base.Seq, cursor.AppliedSeq)
	}
	outbox, _ := d.state.LoadOutbox()
	held, _ := d.state.LoadConflicts(testScope)
	w := newWorkset(base, OutboxForScope(outbox, testScope), held, OutboxEntry{}, time.Now, func() string { return "x" })
	expected := w.expectedLocal()
	actual, err := d.local.db.Records()
	if err != nil {
		d.t.Fatal(err)
	}
	have := map[RecordKey]bool{}
	for _, r := range actual {
		k := RecordKey{Table: r.Table, ID: r.ID}
		have[k] = true
		if !syncmerge.Equal(expected[k], r.Value) {
			d.t.Fatalf("%s: invariant broken for %s: local %s, expected %s", d.name, k, r.Value, expected[k])
		}
	}
	for k := range expected {
		if !have[k] {
			d.t.Fatalf("%s: invariant broken: %s expected but missing locally", d.name, k)
		}
	}
}

// assertConverged checks that devices hold the same records.
func assertConverged(t *testing.T, devices ...*testDevice) {
	t.Helper()
	first := devices[0].rows()
	for _, d := range devices[1:] {
		got := d.rows()
		if len(got) != len(first) {
			t.Fatalf("%s holds %d records, %s holds %d: %v", d.name, len(got), devices[0].name, len(first), keyDiff(first, got))
		}
		for k, v := range first {
			if !syncmerge.Equal([]byte(v), []byte(got[k])) {
				t.Fatalf("%s and %s differ on %s: %s vs %s", devices[0].name, d.name, k, v, got[k])
			}
		}
	}
}

func keyDiff(a, b map[string]string) []string {
	var out []string
	for k := range a {
		if _, ok := b[k]; !ok {
			out = append(out, "-"+k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, "+"+k)
		}
	}
	sort.Strings(out)
	return out
}

// deletesFrom lists the record deletions device appended to the log.
func deletesFrom(t *testing.T, server *memBlobSyncServer, device string) []string {
	var out []string
	for _, b := range server.decodedLog(t, testScope.WorkspaceID) {
		if b.DeviceID != device {
			continue
		}
		if b.Kind == BatchKindSnapshot {
			out = append(out, "whole copy "+b.ChangeID)
		}
		for _, c := range b.Changes {
			if c.After == nil {
				out = append(out, c.Table+"/"+c.ID)
			}
		}
	}
	return out
}

func batchesFrom(t *testing.T, server *memBlobSyncServer, device string) int {
	n := 0
	for _, b := range server.decodedLog(t, testScope.WorkspaceID) {
		if b.DeviceID == device {
			n++
		}
	}
	return n
}

func seedHousehold(t *testing.T, db *store.SQLiteStore) {
	t.Helper()
	if err := db.PutSettings(store.Settings{BaseCurrency: "USD"}); err != nil {
		t.Fatal(err)
	}
	if err := addAccount(db, "acc-1", "Checking"); err != nil {
		t.Fatal(err)
	}
	if err := addCategory(db, "cat-1", "Groceries"); err != nil {
		t.Fatal(err)
	}
	if err := db.PutTransaction(domain.Transaction{
		ID: "tx-1", AccountID: "acc-1", CategoryID: "cat-1",
		Date: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), Amount: money.New(-2500, "USD"), Payee: "Market", Desc: "Market",
	}); err != nil {
		t.Fatal(err)
	}
}

func addAccount(db *store.SQLiteStore, id, name string) error {
	return db.PutAccount(domain.Account{ID: id, Name: name, Class: domain.ClassAsset, Type: domain.AccountType("checking"), Currency: "USD"})
}

func addCategory(db *store.SQLiteStore, id, name string) error {
	return db.PutCategory(domain.Category{ID: id, Name: name, Kind: domain.CategoryKind("expense")})
}

func renameAccount(db *store.SQLiteStore, id, name string) error {
	a, ok, err := db.GetAccount(id)
	if err != nil || !ok {
		return fmt.Errorf("account %s: %v", id, err)
	}
	a.Name = name
	return db.PutAccount(a)
}

func captureDelta(t *testing.T, db *store.SQLiteStore, fn func()) []store.RecordChange {
	t.Helper()
	before, err := db.ChangeCursor()
	if err != nil {
		t.Fatal(err)
	}
	fn()
	after, err := db.ChangeCursor()
	if err != nil {
		t.Fatal(err)
	}
	if after == before {
		return nil
	}
	page, err := db.CaptureChanges(before, after, 100000)
	if err != nil {
		t.Fatal(err)
	}
	return store.CoalesceChanges(page.Changes)
}
