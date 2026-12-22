// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/backendrpc/grpccodec"
	"github.com/monstercameron/CashFlux/internal/syncbridge"
	"google.golang.org/grpc/codes"
)

// TestBankFeedRegisteredOnGRPCBridge drives the bank feed through the real
// bridge: descriptor, JSON codec, auth and entitlement interceptors.
func TestBankFeedRegisteredOnGRPCBridge(t *testing.T) {
	f := newBankFixture(t)
	cfg := f.svc.cfg
	cfg.AuthMode, cfg.Token, cfg.AppOrigin = "token", "bridge-operator-token", "*"
	f.svc.cfg = cfg
	srv := httptest.NewServer(newGRPCBridgeHandler(cfg, f.store, f.svc))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	conn, err := syncbridge.Dial(ctx, syncbridge.Config{ServerURL: srv.URL, Token: "bridge-operator-token"})
	if err != nil {
		t.Fatalf("dial bridge: %v", err)
	}
	defer conn.Close()
	ws := backendrpc.BankWorkspace{Workspace: "home"}
	var st backendrpc.BankFeedStatusResponse
	if err := conn.Invoke(ctx, backendrpc.MethodBankFeedStatus, backendrpc.BankFeedStatusRequest{BankWorkspace: ws}, &st, grpccodec.CallOptions()...); err != nil {
		t.Fatalf("Status over bridge: %v", err)
	}
	if !st.Enabled || st.HasInboxKey {
		t.Fatalf("Status = %+v", st)
	}
	if err := conn.Invoke(ctx, backendrpc.MethodBankFeedSetInboxKey, backendrpc.SetBankInboxKeyRequest{BankWorkspace: ws, PublicKey: f.keys.Public},
		&backendrpc.SetBankInboxKeyResponse{}, grpccodec.CallOptions()...); err != nil {
		t.Fatalf("SetInboxKey over bridge: %v", err)
	}
	var start backendrpc.StartBankLinkResponse
	if err := conn.Invoke(ctx, backendrpc.MethodBankFeedStartLink, backendrpc.StartBankLinkRequest{BankWorkspace: ws, PublicKey: f.keys.Public}, &start, grpccodec.CallOptions()...); err != nil {
		t.Fatalf("StartLink over bridge: %v", err)
	}
	if start.SessionID == "" || start.LinkToken == "" {
		t.Fatalf("StartLink = %+v", start)
	}

	anon, err := syncbridge.Dial(ctx, syncbridge.Config{ServerURL: srv.URL, Token: "not-a-session-token"})
	if err != nil {
		t.Fatalf("dial bridge: %v", err)
	}
	defer anon.Close()
	err = anon.Invoke(ctx, backendrpc.MethodBankFeedPullInbox, backendrpc.PullBankInboxRequest{BankWorkspace: ws}, &backendrpc.PullBankInboxResponse{}, grpccodec.CallOptions()...)
	wantCode(t, "PullInbox with no valid session", err, codes.Unauthenticated)
}
