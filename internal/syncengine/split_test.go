// SPDX-License-Identifier: MIT

package syncengine

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/store"
)

func bigChange(id string, size int) store.RecordChange {
	after, _ := json.Marshal(map[string]string{"id": id, "name": strings.Repeat("x", size)})
	return store.RecordChange{Table: "accounts", ID: id, After: after}
}

func TestSplitOutboxEntryKeepsEveryPartUnderTheLimitInOrder(t *testing.T) {
	var changes []store.RecordChange
	for i := 0; i < 40; i++ {
		changes = append(changes, bigChange(fmt.Sprintf("a%02d", i), 20<<10))
	}
	changes = append(changes, bigChange("huge", MaxRecordBatchBytes+1))
	entry := OutboxEntry{ChangeID: "c1", Kind: BatchKindRecords, Changes: changes}

	parts := SplitOutboxEntry(entry)
	if len(parts) < 3 {
		t.Fatalf("got %d parts, want the entry split", len(parts))
	}
	var ids []string
	var got []store.RecordChange
	for i, p := range parts {
		want := "c1"
		if i > 0 {
			want = fmt.Sprintf("c1~%d", i+1)
		}
		if p.ChangeID != want {
			t.Fatalf("part %d id = %q, want %q", i, p.ChangeID, want)
		}
		size := 0
		for _, c := range p.Changes {
			size += recordChangeSize(c)
		}
		if size > MaxRecordBatchBytes && len(p.Changes) > 1 {
			t.Fatalf("part %d holds %d bytes in %d changes", i, size, len(p.Changes))
		}
		ids = append(ids, p.ChangeID)
		got = append(got, p.Changes...)
	}
	if len(got) != len(changes) {
		t.Fatalf("parts hold %d changes, want %d", len(got), len(changes))
	}
	for i := range changes {
		if got[i].ID != changes[i].ID {
			t.Fatalf("change %d = %s, want %s (order lost)", i, got[i].ID, changes[i].ID)
		}
	}
	again := SplitOutboxEntry(entry)
	for i := range again {
		if again[i].ChangeID != ids[i] {
			t.Fatal("splitting the same entry again gave different ids")
		}
	}
}

func TestSplitOutboxEntryLeavesSmallAckedAndSnapshotEntriesAlone(t *testing.T) {
	small := OutboxEntry{ChangeID: "s", Kind: BatchKindRecords, Changes: []store.RecordChange{bigChange("a", 10), bigChange("b", 10)}}
	acked := OutboxEntry{ChangeID: "k", Kind: BatchKindRecords, AckedSeq: 4, Changes: []store.RecordChange{bigChange("a", MaxRecordBatchBytes), bigChange("b", MaxRecordBatchBytes)}}
	snap := OutboxEntry{ChangeID: "w", Kind: BatchKindSnapshot, SnapshotJSON: json.RawMessage(`{}`)}
	for _, e := range []OutboxEntry{small, acked, snap} {
		if parts := SplitOutboxEntry(e); len(parts) != 1 || parts[0].ChangeID != e.ChangeID {
			t.Fatalf("%s was split into %d parts", e.ChangeID, len(parts))
		}
	}
}

// limitTransport refuses any change blob over max, as the server does.
type limitTransport struct {
	Transport
	max int
}

func (l *limitTransport) AppendChanges(ctx context.Context, req backendrpc.AppendChangesRequest) (backendrpc.AppendChangesResponse, error) {
	for _, c := range req.Changes {
		if len(c.Blob) > l.max {
			return backendrpc.AppendChangesResponse{}, fmt.Errorf("change blob exceeds configured size limit")
		}
	}
	return l.Transport.AppendChanges(ctx, req)
}

// A large edit (a bank's whole history) is uploaded as several changes the
// server accepts, and an oversized change queued by an older version is split
// before it is sent instead of failing on every sync.
func TestALargeEditSyncsUnderTheServersSizeLimit(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("queuedByOlderVersion=%v", legacy), func(t *testing.T) {
			server := newMemBlobSyncServer()
			limited := &limitTransport{Transport: server, max: 1 << 20}
			a := newDevice(t, limited, "A")
			seedHousehold(t, a.local.db)
			a.sync()
			b := newDevice(t, server, "B", fresh)
			b.sync()

			name := strings.Repeat("n", 4<<10)
			a.edit(func(db *store.SQLiteStore) error {
				for i := 0; i < 600; i++ {
					if err := addAccount(db, fmt.Sprintf("bulk-%03d", i), fmt.Sprintf("%s %d", name, i)); err != nil {
						return err
					}
				}
				return nil
			})
			if legacy {
				queued := a.outbox()
				merged := queued[0]
				for _, e := range queued[1:] {
					merged.Changes = append(merged.Changes, e.Changes...)
				}
				if err := a.state.SaveOutbox([]OutboxEntry{merged}); err != nil {
					t.Fatal(err)
				}
			}
			if err := a.engine.SyncOnce(context.Background()); err != nil {
				t.Fatalf("sync: %v", err)
			}
			if n := len(a.outbox()); n != 0 {
				t.Fatalf("%d entries still waiting to upload", n)
			}
			b.sync()
			assertConverged(t, a, b)
			if !b.has("accounts", "bulk-599") {
				t.Fatal("the other device did not receive the edit")
			}
		})
	}
}
