// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/conflictcheckpoint"
	"github.com/monstercameron/CashFlux/internal/sharedws"
)

// A member who edited a shared household before its first copy arrived has
// no dataset owner recorded yet. Its conflict copies must still be saved,
// or its sync stays stuck on "client ownership must be verified".
func TestConflictOwnerVerifiedForMemberBeforeFirstCopy(t *testing.T) {
	scope := conflictcheckpoint.Scope{ServerID: "srv", AccountID: "member", WorkspaceID: "sh-1"}
	var state sharedws.LocalState
	state.SetMark(sharedws.WorkspaceMark{Binding: sharedws.Binding{ServerID: "srv", OwnerUserID: "owner", WorkspaceID: "ws", SelfUserID: "member", LocalID: "sh-1"}})
	raw, err := state.Encode()
	if err != nil {
		t.Fatal(err)
	}
	previousState, previousOwner := browserstore.GetString(sharingStateKey), browserstore.GetString(datasetOwnerKey)
	defer func() {
		browserstore.SetMemory(sharingStateKey, previousState)
		browserstore.SetMemory(datasetOwnerKey, previousOwner)
	}()
	browserstore.SetMemory(sharingStateKey, raw)
	tests := []struct {
		name, owner string
		scope       conflictcheckpoint.Scope
		want        bool
	}{
		{"unclaimed member workspace", "", scope, true},
		{"claimed by the member", `{"serverId":"srv","userId":"member"}`, scope, true},
		{"claimed by another account", `{"serverId":"srv","userId":"owner"}`, scope, false},
		{"unclaimed workspace of the account's own", "", conflictcheckpoint.Scope{ServerID: "srv", AccountID: "member", WorkspaceID: "default"}, false},
		{"unclaimed member workspace for another account", "", conflictcheckpoint.Scope{ServerID: "srv", AccountID: "someone", WorkspaceID: "sh-1"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			browserstore.SetMemory(datasetOwnerKey, tc.owner)
			if got := conflictOwnerVerified(tc.scope); got != tc.want {
				t.Fatalf("conflictOwnerVerified = %v, want %v", got, tc.want)
			}
		})
	}
}
