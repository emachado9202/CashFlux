// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/sharedws"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// sharingRPC implements sharedws.RPC over the services worker. Every call
// but GetInvite carries the signed-in session (with the usual one-shot
// refresh); GetInvite is pre-auth and goes to serverURL directly.
type sharingRPC struct {
	// serverURL overrides the configured server for pre-auth GetInvite, so a
	// fresh browser can look an invite up before it is connected.
	serverURL string
}

var _ sharedws.RPC = sharingRPC{}

func sharingCall[Req, Resp any](ctx context.Context, method string, req Req) (Resp, error) {
	var resp Resp
	pr := uistate.LoadPrefs().Normalize()
	err := invokeAuthed(ctx, pr, method, req, &resp)
	return resp, err
}

func (sharingRPC) PutAccountKeys(ctx context.Context, req backendrpc.PutAccountKeysRequest) (backendrpc.PutAccountKeysResponse, error) {
	return sharingCall[backendrpc.PutAccountKeysRequest, backendrpc.PutAccountKeysResponse](ctx, backendrpc.MethodSharingPutAccountKeys, req)
}

func (sharingRPC) GetAccountKeys(ctx context.Context, req backendrpc.GetAccountKeysRequest) (backendrpc.GetAccountKeysResponse, error) {
	return sharingCall[backendrpc.GetAccountKeysRequest, backendrpc.GetAccountKeysResponse](ctx, backendrpc.MethodSharingGetAccountKeys, req)
}

func (sharingRPC) CreateInvite(ctx context.Context, req backendrpc.CreateInviteRequest) (backendrpc.CreateInviteResponse, error) {
	return sharingCall[backendrpc.CreateInviteRequest, backendrpc.CreateInviteResponse](ctx, backendrpc.MethodSharingCreateInvite, req)
}

// GetInvite is pre-auth. The worker refuses an empty bearer client-side, so
// a placeholder is sent when there is no session; the server skips auth for
// this method (the same approach authcards.go uses for Register/Login).
func (r sharingRPC) GetInvite(ctx context.Context, req backendrpc.GetInviteRequest) (backendrpc.GetInviteResponse, error) {
	pr := uistate.LoadPrefs().Normalize()
	endpoint := r.serverURL
	if endpoint == "" {
		endpoint = pr.ServerURL
	}
	token := ""
	if normalizedBackendEndpoint(endpoint) == normalizedBackendEndpoint(pr.ServerURL) {
		token = effectiveServerToken(pr)
	}
	if token == "" {
		token = "invite"
	}
	var resp backendrpc.GetInviteResponse
	err := invokeWorkerRPC(ctx, endpoint, token, backendrpc.MethodSharingGetInvite, req, &resp)
	return resp, err
}

func (sharingRPC) AcceptInvite(ctx context.Context, req backendrpc.AcceptInviteRequest) (backendrpc.AcceptInviteResponse, error) {
	return sharingCall[backendrpc.AcceptInviteRequest, backendrpc.AcceptInviteResponse](ctx, backendrpc.MethodSharingAcceptInvite, req)
}

func (sharingRPC) ListPendingAcceptances(ctx context.Context, req backendrpc.ListPendingAcceptancesRequest) (backendrpc.ListPendingAcceptancesResponse, error) {
	return sharingCall[backendrpc.ListPendingAcceptancesRequest, backendrpc.ListPendingAcceptancesResponse](ctx, backendrpc.MethodSharingListPendingAcceptances, req)
}

func (sharingRPC) PutKeyWraps(ctx context.Context, req backendrpc.PutKeyWrapsRequest) (backendrpc.PutKeyWrapsResponse, error) {
	return sharingCall[backendrpc.PutKeyWrapsRequest, backendrpc.PutKeyWrapsResponse](ctx, backendrpc.MethodSharingPutKeyWraps, req)
}

func (sharingRPC) GetMyKeyWraps(ctx context.Context, req backendrpc.GetMyKeyWrapsRequest) (backendrpc.GetMyKeyWrapsResponse, error) {
	return sharingCall[backendrpc.GetMyKeyWrapsRequest, backendrpc.GetMyKeyWrapsResponse](ctx, backendrpc.MethodSharingGetMyKeyWraps, req)
}

func (sharingRPC) ListMembers(ctx context.Context, req backendrpc.ListMembersRequest) (backendrpc.ListMembersResponse, error) {
	return sharingCall[backendrpc.ListMembersRequest, backendrpc.ListMembersResponse](ctx, backendrpc.MethodSharingListMembers, req)
}

func (sharingRPC) RemoveMember(ctx context.Context, req backendrpc.RemoveMemberRequest) (backendrpc.RemoveMemberResponse, error) {
	return sharingCall[backendrpc.RemoveMemberRequest, backendrpc.RemoveMemberResponse](ctx, backendrpc.MethodSharingRemoveMember, req)
}

func (sharingRPC) RevokeInvite(ctx context.Context, req backendrpc.RevokeInviteRequest) (backendrpc.RevokeInviteResponse, error) {
	return sharingCall[backendrpc.RevokeInviteRequest, backendrpc.RevokeInviteResponse](ctx, backendrpc.MethodSharingRevokeInvite, req)
}

func (sharingRPC) ListSharedWorkspaces(ctx context.Context, req backendrpc.ListSharedWorkspacesRequest) (backendrpc.ListSharedWorkspacesResponse, error) {
	return sharingCall[backendrpc.ListSharedWorkspacesRequest, backendrpc.ListSharedWorkspacesResponse](ctx, backendrpc.MethodSharingListSharedWorkspaces, req)
}
