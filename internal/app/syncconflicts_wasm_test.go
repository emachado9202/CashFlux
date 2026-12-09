// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	uic "github.com/monstercameron/GoWebComponents/v8/ui"
)

// fakeConflictResolver records Resolve calls and drops the resolved records
// from its conflict set, like the engine.
type fakeConflictResolver struct {
	mu    sync.Mutex
	items []syncconflict.Item
	calls [][]syncconflict.Resolution
	err   error
}

func (f *fakeConflictResolver) Conflicts() []syncconflict.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]syncconflict.Item(nil), f.items...)
}

func (f *fakeConflictResolver) Resolve(_ context.Context, rs []syncconflict.Resolution) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, rs)
	if f.err != nil {
		return f.err
	}
	done := map[string]bool{}
	for _, r := range rs {
		done[r.Table+"/"+r.ID] = true
	}
	kept := f.items[:0]
	for _, it := range f.items {
		if !done[it.Table+"/"+it.ID] {
			kept = append(kept, it)
		}
	}
	f.items = kept
	return nil
}

func (f *fakeConflictResolver) Calls() [][]syncconflict.Resolution {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]syncconflict.Resolution(nil), f.calls...)
}

func conflictFixtureItems() []syncconflict.Item {
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	return []syncconflict.Item{
		{
			Table: "transactions", ID: "t1", DisplayName: "Market", Kind: syncconflict.KindEditEdit,
			Ours:              json.RawMessage(`{"id":"t1","desc":"Market","amount":{"Amount":-1250,"Currency":"USD"},"categoryId":"c2","note":"same"}`),
			Theirs:            json.RawMessage(`{"id":"t1","desc":"Market","amount":{"Amount":-1300,"Currency":"USD"},"categoryId":"c1","note":"same"}`),
			AutoMerged:        json.RawMessage(`{"id":"t1","desc":"Market","amount":{"Amount":-1250,"Currency":"USD"},"categoryId":"c2","note":"same"}`),
			ConflictingFields: []string{"amount", "categoryId"},
			OursChangedAt:     at, TheirsChangedAt: at.Add(time.Hour), TheirsDevice: "Erick's iPhone",
		},
		{
			Table: "accounts", ID: "a1", DisplayName: "Savings", Kind: syncconflict.KindDeleteEdit,
			Theirs:        json.RawMessage(`{"id":"a1","name":"Savings","currency":"USD"}`),
			OursChangedAt: at, TheirsChangedAt: at, TheirsAuthor: "Ana",
		},
		{
			Table: "categories", ID: "c7", DisplayName: "Pets", Kind: syncconflict.KindCreateCreate,
			Ours:              json.RawMessage(`{"id":"c7","name":"Pets","kind":"expense"}`),
			Theirs:            json.RawMessage(`{"id":"c7","name":"Pet care","kind":"expense"}`),
			ConflictingFields: []string{"name"},
		},
	}
}

// installFakeResolver points the seam at a fake and restores it afterwards.
func installFakeResolver(t *testing.T, f *fakeConflictResolver) {
	t.Helper()
	prev := currentConflictResolver
	if f == nil {
		currentConflictResolver = func() syncconflict.Resolver { return nil }
	} else {
		currentConflictResolver = func() syncconflict.Resolver { return f }
	}
	syncConflictsUI.Set(syncConflictsUIState{})
	t.Cleanup(func() {
		currentConflictResolver = prev
		syncConflictsUI.Set(syncConflictsUIState{})
		notifySyncConflictsChanged()
	})
}

func conflictsFixture(t *testing.T, node uic.Node) *render.Fixture {
	t.Helper()
	return cloudTestFixture(t, node)
}

func byTestID(f *render.Fixture, id string) *render.QueryNode {
	for _, tag := range []string{"button", "a", "div", "section", "p", "tr", "td", "h2", "table"} {
		if n := cloudTestID(f, tag, id); n != nil {
			return n
		}
	}
	return nil
}

func mustTestID(t *testing.T, f *render.Fixture, id string) *render.QueryNode {
	t.Helper()
	n := byTestID(f, id)
	if n == nil {
		t.Fatalf("missing data-testid %q in:\n%s", id, f.Text())
	}
	return n
}

// waitForCalls lets the Resolve goroutine run and the screen re-render.
func waitForCalls(t *testing.T, f *render.Fixture, fake *fakeConflictResolver, n int) [][]syncconflict.Resolution {
	t.Helper()
	for i := 0; i < 100; i++ {
		f.Stabilize()
		if calls := fake.Calls(); len(calls) >= n && !syncConflictsUI.Get().Busy {
			f.Stabilize()
			return calls
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("Resolve called %d times, want %d", len(fake.Calls()), n)
	return nil
}

func TestSyncConflictsScreenEmptyState(t *testing.T) {
	for name, fake := range map[string]*fakeConflictResolver{"no engine": nil, "no conflicts": {}} {
		t.Run(name, func(t *testing.T) {
			installFakeResolver(t, fake)
			f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))
			if mustTestID(t, f, "sync-conflicts-empty").Text() == "" || byTestID(f, "sync-conflicts-keep-all-ours") != nil {
				t.Fatal("empty state should show only the in-sync message")
			}
		})
	}
}

func TestSyncConflictsScreenRowsAndDetail(t *testing.T) {
	fake := &fakeConflictResolver{items: conflictFixtureItems()}
	installFakeResolver(t, fake)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))

	for _, id := range []string{"sync-conflict-row-transactions-t1", "sync-conflict-row-accounts-a1", "sync-conflict-row-categories-c7"} {
		mustTestID(t, f, id)
	}
	if got := mustTestID(t, f, "sync-conflicts-count").Text(); got != uistate.T("syncConflicts.countMany", 3) {
		t.Errorf("count = %q", got)
	}
	// Accounts sort first, so the delete-edit record is selected by default.
	row := mustTestID(t, f, "sync-conflict-row-accounts-a1")
	if row.Attr("aria-current") != "true" {
		t.Error("first row is not selected by default")
	}
	if byTestID(f, "sync-conflict-apply-fields") != nil || byTestID(f, "sync-conflict-keep-both") != nil {
		t.Error("delete-edit must offer only whole-record choices")
	}
	mustTestID(t, f, "sync-conflict-outcomes")

	// The edit-edit record shows both values, highlighted, with the rest collapsed.
	mustTestID(t, f, "sync-conflict-row-transactions-t1").Click()
	f.Stabilize()
	amount := mustTestID(t, f, "sync-conflict-field-amount")
	if amount.Attr("class") != "sync-conflicts-field is-conflicting" {
		t.Errorf("amount row class = %q", amount.Attr("class"))
	}
	if got := amount.Text(); !containsAll(got, "-$12.50", "-$13.00") {
		t.Errorf("amount row = %q", got)
	}
	if got := mustTestID(t, f, "sync-conflict-same").Text(); got != uistate.T("syncConflicts.sameMany", 2) {
		t.Errorf("same = %q", got)
	}
	if !mustTestID(t, f, "sync-conflict-apply-fields").Property("disabled").(bool) {
		t.Error("apply must be disabled until every field has a choice")
	}
}

func TestSyncConflictsKeepOursAndTheirs(t *testing.T) {
	for _, tc := range []struct {
		button string
		want   syncconflict.Choice
	}{
		{"sync-conflict-keep-ours", syncconflict.ChoiceOurs},
		{"sync-conflict-keep-theirs", syncconflict.ChoiceTheirs},
	} {
		t.Run(tc.button, func(t *testing.T) {
			fake := &fakeConflictResolver{items: conflictFixtureItems()}
			installFakeResolver(t, fake)
			f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))
			mustTestID(t, f, "sync-conflict-row-transactions-t1").Click()
			f.Stabilize()
			mustTestID(t, f, tc.button).Click()
			calls := waitForCalls(t, f, fake, 1)
			want := []syncconflict.Resolution{{Table: "transactions", ID: "t1", Choice: tc.want}}
			if !reflect.DeepEqual(calls[0], want) {
				t.Fatalf("Resolve(%+v), want %+v", calls[0], want)
			}
			mustTestID(t, f, "sync-conflicts-saved")
			if byTestID(f, "sync-conflict-row-transactions-t1") != nil {
				t.Error("resolved row still listed after the revision bump")
			}
		})
	}
}

func TestSyncConflictsPerFieldChoice(t *testing.T) {
	fake := &fakeConflictResolver{items: conflictFixtureItems()}
	installFakeResolver(t, fake)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))
	mustTestID(t, f, "sync-conflict-row-transactions-t1").Click()
	f.Stabilize()

	pick := func(id string) {
		t.Helper()
		for _, n := range f.AllByRole("radio") {
			if n.Attr("data-testid") == id {
				n.Click()
				f.Stabilize()
				return
			}
		}
		t.Fatalf("radio %q not found", id)
	}
	pick("sync-conflict-pick-amount-theirs")
	if got := mustTestID(t, f, "sync-conflict-result-amount").Text(); !containsAll(got, "-$13.00") {
		t.Errorf("result preview = %q", got)
	}
	mustTestID(t, f, "sync-conflict-apply-hint")
	pick("sync-conflict-pick-categoryId-ours")
	apply := mustTestID(t, f, "sync-conflict-apply-fields")
	if apply.Property("disabled").(bool) {
		t.Fatal("apply still disabled after every field was chosen")
	}
	apply.Click()
	calls := waitForCalls(t, f, fake, 1)
	want := []syncconflict.Resolution{{Table: "transactions", ID: "t1", Choice: syncconflict.ChoiceFields,
		Fields: map[string]syncconflict.Side{"amount": syncconflict.SideTheirs, "categoryId": syncconflict.SideOurs}}}
	if !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("Resolve(%+v), want %+v", calls[0], want)
	}
}

func TestSyncConflictsKeepBoth(t *testing.T) {
	fake := &fakeConflictResolver{items: conflictFixtureItems()}
	installFakeResolver(t, fake)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))
	mustTestID(t, f, "sync-conflict-row-categories-c7").Click()
	f.Stabilize()
	mustTestID(t, f, "sync-conflict-keep-both").Click()
	calls := waitForCalls(t, f, fake, 1)
	if want := []syncconflict.Resolution{{Table: "categories", ID: "c7", Choice: syncconflict.ChoiceBoth}}; !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("Resolve(%+v), want %+v", calls[0], want)
	}
}

func TestSyncConflictsBulkWithConfirmation(t *testing.T) {
	fake := &fakeConflictResolver{items: conflictFixtureItems()}
	installFakeResolver(t, fake)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))

	mustTestID(t, f, "sync-conflicts-keep-all-theirs").Click()
	f.Stabilize()
	mustTestID(t, f, "sync-conflicts-bulk-confirm")
	mustTestID(t, f, "sync-conflicts-bulk-cancel").Click()
	f.Stabilize()
	if byTestID(f, "sync-conflicts-bulk-confirm") != nil || len(fake.Calls()) != 0 {
		t.Fatal("cancel must close the confirmation without saving")
	}

	mustTestID(t, f, "sync-conflicts-keep-all-theirs").Click()
	f.Stabilize()
	mustTestID(t, f, "sync-conflicts-bulk-yes").Click()
	calls := waitForCalls(t, f, fake, 1)
	if len(calls[0]) != 3 {
		t.Fatalf("bulk resolved %d records, want 3", len(calls[0]))
	}
	for _, r := range calls[0] {
		if r.Choice != syncconflict.ChoiceTheirs || len(r.Fields) != 0 {
			t.Errorf("bulk resolution %+v", r)
		}
	}
	mustTestID(t, f, "sync-conflicts-empty")
}

func TestSyncConflictsResolveErrorIsPlainEnglish(t *testing.T) {
	fake := &fakeConflictResolver{items: conflictFixtureItems(), err: errors.New("engine: storage unavailable")}
	installFakeResolver(t, fake)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))
	mustTestID(t, f, "sync-conflict-keep-ours").Click()
	waitForCalls(t, f, fake, 1)
	if got := mustTestID(t, f, "sync-conflicts-error").Text(); got != uistate.T("syncConflicts.errSave") {
		t.Errorf("error = %q", got)
	}
	mustTestID(t, f, "sync-conflict-row-accounts-a1")
}

func TestSyncConflictsSelectingRowKeepsSaveInProgress(t *testing.T) {
	fake := &fakeConflictResolver{items: conflictFixtureItems()}
	installFakeResolver(t, fake)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsScreen))
	syncConflictsUI.Set(syncConflictsUIState{Busy: true, Err: "old"})
	f.Stabilize()
	mustTestID(t, f, "sync-conflict-row-transactions-t1").Click()
	f.Stabilize()
	if st := syncConflictsUI.Get(); !st.Busy || st.Err != "" {
		t.Fatalf("status after selecting = %+v, want busy with no error", st)
	}
	if !mustTestID(t, f, "sync-conflict-keep-ours").Property("disabled").(bool) {
		t.Error("decision buttons enabled while a save is running")
	}
}

func TestSyncConflictsBadgeCount(t *testing.T) {
	installFakeResolver(t, nil)
	f := conflictsFixture(t, uic.CreateElement(SyncConflictsBadge))
	if byTestID(f, "sync-conflicts-badge") != nil {
		t.Fatal("badge shown with no conflicts")
	}

	fake := &fakeConflictResolver{items: conflictFixtureItems()}
	currentConflictResolver = func() syncconflict.Resolver { return fake }
	notifySyncConflictsChanged()
	f.Stabilize()
	badge := mustTestID(t, f, "sync-conflicts-badge")
	if badge.Attr("data-count") != "3" || badge.Text() != uistate.T("syncConflicts.badgeMany", 3) {
		t.Errorf("badge = %q (count %s)", badge.Text(), badge.Attr("data-count"))
	}
	if badge.Attr("href") != uistate.RoutePath(syncConflictsPath) {
		t.Errorf("badge href = %q", badge.Attr("href"))
	}

	fake.mu.Lock()
	fake.items = fake.items[:1]
	fake.mu.Unlock()
	notifySyncConflictsChanged()
	f.Stabilize()
	if got := mustTestID(t, f, "sync-conflicts-badge").Text(); got != uistate.T("syncConflicts.badgeOne") {
		t.Errorf("badge = %q", got)
	}
}

func TestSyncConflictsTypedNilResolverIsInactive(t *testing.T) {
	var typed *fakeConflictResolver
	prev := currentConflictResolver
	t.Cleanup(func() { currentConflictResolver = prev })
	currentConflictResolver = func() syncconflict.Resolver { return typed }
	if activeConflictResolver() != nil {
		t.Fatal("typed nil resolver treated as active")
	}
}

func containsAll(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}
