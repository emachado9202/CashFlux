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

// TestSharingRegisteredOnGRPCBridgePreAuth drives the invitee's pre-sign-in
// path through the real bridge with registration closed: GetInvite and
// RegisterWithInvite need no session, plain Register stays disabled, and the
// other Sharing RPCs still require one.
func TestSharingRegisteredOnGRPCBridgePreAuth(t *testing.T) {
	f := newSharingFixture(t, Config{}, false)
	cfg := Config{AuthMode: "token", Token: "bridge-operator-token", AppOrigin: "*", RegistrationOpen: false}
	srv := httptest.NewServer(NewGRPCBridgeHandler(cfg, f.store))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	conn, err := syncbridge.Dial(ctx, syncbridge.Config{ServerURL: srv.URL, Token: "not-a-session-token"})
	if err != nil {
		t.Fatalf("dial bridge: %v", err)
	}
	defer conn.Close()

	var invite backendrpc.GetInviteResponse
	if err := conn.Invoke(ctx, backendrpc.MethodSharingGetInvite, backendrpc.GetInviteRequest{Token: f.token}, &invite, grpccodec.CallOptions()...); err != nil {
		t.Fatalf("GetInvite over bridge with no valid session: %v", err)
	}
	if invite.Status != backendrpc.InviteStatusPending || invite.OwnerUserID != f.owner {
		t.Fatalf("GetInvite = %+v", invite)
	}

	var pair backendrpc.TokenPairResponse
	err = conn.Invoke(ctx, backendrpc.MethodAuthRegister, backendrpc.RegisterRequest{Username: "walkin", Password: "correct-horse-battery"}, &pair, grpccodec.CallOptions()...)
	wantCode(t, "Register over bridge while closed", err, codes.Unimplemented)

	if err := conn.Invoke(ctx, backendrpc.MethodAuthRegisterWithInvite, backendrpc.RegisterWithInviteRequest{Token: f.token, Username: "carla", Password: "correct-horse-battery", DeviceLabel: "bridge-phone"}, &pair, grpccodec.CallOptions()...); err != nil {
		t.Fatalf("RegisterWithInvite over bridge: %v", err)
	}
	if pair.AccessToken == "" || pair.RefreshToken == "" || pair.RecoveryCode == "" {
		t.Fatalf("RegisterWithInvite response = %+v", pair)
	}

	var shared backendrpc.ListSharedWorkspacesResponse
	err = conn.Invoke(ctx, backendrpc.MethodSharingListSharedWorkspaces, backendrpc.ListSharedWorkspacesRequest{}, &shared, grpccodec.CallOptions()...)
	wantCode(t, "ListSharedWorkspaces with no valid session", err, codes.Unauthenticated)
}
