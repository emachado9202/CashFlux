// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/workspace"
)

// A removed member sees a calm, plain-English state that names the household
// and the owner, whatever the connection is doing, and its sync is not
// started again.
func TestRemovedMemberSeesPlainAccessEndedStatus(t *testing.T) {
	binding := sharedws.Binding{ServerID: "srv", OwnerUserID: "owner-id", OwnerUsername: "maria", WorkspaceID: "ws", SelfUserID: "member", LocalID: "sh-1"}
	registry, err := json.Marshal(workspace.Registry{}.Add("default", "Default").Add("sh-1", "maria's household").SetActive("sh-1"))
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{sharingStateKey, workspacesKey, syncStatusKey}
	saved := map[string]string{}
	for _, key := range keys {
		saved[key] = browserstore.GetString(key)
	}
	defer func() {
		for key, value := range saved {
			browserstore.SetMemory(key, value)
		}
	}()
	browserstore.SetMemory(workspacesKey, string(registry))
	browserstore.SetMemory(syncStatusKey, `{"state":"error","message":"sharedws: load key wraps: workspace not found"}`)
	setMark := func(ended bool) {
		var state sharedws.LocalState
		state.SetMark(sharedws.WorkspaceMark{Binding: binding, AccessEnded: ended})
		raw, err := state.Encode()
		if err != nil {
			t.Fatal(err)
		}
		browserstore.SetMemory(sharingStateKey, raw)
	}

	setMark(false)
	if sharedAccessEnded("sh-1") {
		t.Fatal("a member with access was reported removed")
	}
	if st := loadSyncStatus(); st.State == syncStateAccessEnded {
		t.Fatalf("status before removal = %+v", st)
	}

	setMark(true)
	if !sharedAccessEnded("sh-1") {
		t.Fatal("the removal was not read back")
	}
	st := loadSyncStatus()
	if st.State != syncStateAccessEnded {
		t.Fatalf("state = %q, want %q", st.State, syncStateAccessEnded)
	}
	want := "You no longer have access to maria's household. Ask maria to invite you again."
	if st.Message != want {
		t.Fatalf("message = %q, want %q", st.Message, want)
	}
	if strings.Contains(st.Message, "workspace not found") {
		t.Fatal("the raw server error reached the person")
	}
	if _, cls, ok := syncChipFace(st.State); !ok || strings.Contains(cls, "sync-err") {
		t.Fatalf("chip face = %q %v, want a visible calm chip", cls, ok)
	}
	if tone, ok := syncPulseTone(st.State); !ok || tone == "sync-err" {
		t.Fatalf("pulse tone = %q %v, want a visible calm indicator", tone, ok)
	}
	if label := syncStatusLabel(); label != "No longer shared with you" {
		t.Fatalf("label = %q", label)
	}
	// The owner's own workspace is never reported this way.
	var own sharedws.LocalState
	own.SetMark(sharedws.WorkspaceMark{Binding: sharedws.Binding{ServerID: "srv", OwnerUserID: "member", WorkspaceID: "sh-1", SelfUserID: "member", LocalID: "sh-1"}, AccessEnded: true})
	raw, _ := own.Encode()
	browserstore.SetMemory(sharingStateKey, raw)
	if sharedAccessEnded("sh-1") {
		t.Fatal("an owner workspace was reported removed")
	}
}
