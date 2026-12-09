// SPDX-License-Identifier: MIT

package sharedws

import (
	"testing"

	"github.com/monstercameron/CashFlux/internal/syncstate"
)

func TestConflictOwnerVerified(t *testing.T) {
	me := syncstate.DatasetOwner{ServerID: "srv", UserID: "member"}
	member := &Binding{ServerID: "srv", OwnerUserID: "owner", WorkspaceID: "ws", SelfUserID: "member", LocalID: "sh-1"}
	own := &Binding{ServerID: "srv", OwnerUserID: "member", WorkspaceID: "sh-1", SelfUserID: "member", LocalID: "sh-1"}
	with := func(edit func(*Binding)) *Binding { b := *member; edit(&b); return &b }
	tests := []struct {
		name     string
		owner    syncstate.DatasetOwner
		signedIn syncstate.DatasetOwner
		localID  string
		binding  *Binding
		want     bool
	}{
		{"claimed by the signed-in account", me, me, "default", nil, true},
		{"claimed by the signed-in account in a member workspace", me, me, "sh-1", member, true},
		{"member edited before the first copy arrived", syncstate.DatasetOwner{}, me, "sh-1", member, true},
		{"unclaimed outside a shared workspace", syncstate.DatasetOwner{}, me, "default", nil, false},
		{"unclaimed in the account's own shared workspace", syncstate.DatasetOwner{}, me, "sh-1", own, false},
		{"claimed by another account", syncstate.DatasetOwner{ServerID: "srv", UserID: "someone"}, me, "sh-1", member, false},
		{"claimed on another server", syncstate.DatasetOwner{ServerID: "other", UserID: "member"}, me, "sh-1", member, false},
		{"binding for another account", syncstate.DatasetOwner{}, me, "sh-1", with(func(b *Binding) { b.SelfUserID = "someone" }), false},
		{"binding on another server", syncstate.DatasetOwner{}, me, "sh-1", with(func(b *Binding) { b.ServerID = "other" }), false},
		{"binding for another workspace", syncstate.DatasetOwner{}, me, "sh-2", member, false},
		{"no workspace", syncstate.DatasetOwner{}, me, "", with(func(b *Binding) { b.LocalID = "" }), false},
		{"signed-in identity unknown", syncstate.DatasetOwner{}, syncstate.DatasetOwner{ServerID: "srv"}, "sh-1", member, false},
		{"empty owner and empty identity", syncstate.DatasetOwner{}, syncstate.DatasetOwner{}, "sh-1", member, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ConflictOwnerVerified(tc.owner, tc.signedIn, tc.localID, tc.binding); got != tc.want {
				t.Fatalf("ConflictOwnerVerified = %v, want %v", got, tc.want)
			}
		})
	}
}
