// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"errors"
	"testing"

	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
)

func TestMemberAccessError(t *testing.T) {
	member := Binding{ServerID: testServer, OwnerUserID: "alice", WorkspaceID: "default", SelfUserID: "bob", LocalID: "local-bob"}
	owner := Binding{ServerID: testServer, OwnerUserID: "alice", WorkspaceID: "default", SelfUserID: "alice", LocalID: "default"}
	tests := []struct {
		name    string
		binding Binding
		err     error
		ended   bool
	}{
		{"member told the workspace is not found", member, &rpcprotocol.Error{Code: "NotFound", Message: "workspace not found"}, true},
		{"member told so through a wrapped error", member, errors.Join(errors.New("list v2 changes"), &rpcprotocol.Error{Code: "NotFound"}), true},
		{"member with read-only access", member, &rpcprotocol.Error{Code: "PermissionDenied"}, false},
		{"member while the server is busy", member, &rpcprotocol.Error{Code: "Unavailable"}, false},
		{"member offline", member, errors.New("connection refused"), false},
		{"owner told the workspace is not found", owner, &rpcprotocol.Error{Code: "NotFound"}, false},
		{"no error", member, nil, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MemberAccessError(tc.binding, tc.err)
			if errors.Is(got, ErrAccessEnded) != tc.ended {
				t.Fatalf("MemberAccessError(%v) = %v, want ended=%v", tc.err, got, tc.ended)
			}
			if tc.err != nil && !errors.Is(got, tc.err) {
				t.Fatalf("the original error was lost: %v", got)
			}
			if tc.err == nil && got != nil {
				t.Fatalf("no error became %v", got)
			}
		})
	}
}

// A removed member's key chain request reports that access ended, so the
// device can stop syncing and say so instead of retrying a raw error.
func TestRemovedMemberKeyChainReportsAccessEnded(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	b := w.join(t, "bob", w.guest, w.invite(t))
	w.s.failGetWraps = &rpcprotocol.Error{Code: "NotFound", Message: "workspace not found"}
	if _, err := LoadKeyChain(ctx, w.s.as("bob"), w.guest.Keys, b); !errors.Is(err, ErrAccessEnded) {
		t.Fatalf("LoadKeyChain err = %v, want access ended", err)
	}
	if _, _, err := LoadKeyChainSkippingOld(ctx, w.s.as("bob"), w.guest.Keys, b); !errors.Is(err, ErrAccessEnded) {
		t.Fatalf("LoadKeyChainSkippingOld err = %v, want access ended", err)
	}
	if _, err := LoadKeyChain(ctx, w.s.as("alice"), w.owner.Keys, w.ownerB); errors.Is(err, ErrAccessEnded) {
		t.Fatal("an owner was told their access ended")
	}
	w.s.failGetWraps = errors.New("connection refused")
	if _, err := LoadKeyChain(ctx, w.s.as("bob"), w.guest.Keys, b); err == nil || errors.Is(err, ErrAccessEnded) {
		t.Fatalf("a network failure was taken for removal: %v", err)
	}
}
