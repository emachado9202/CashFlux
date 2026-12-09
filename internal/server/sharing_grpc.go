// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc"
)

type sharingServer interface {
	PutAccountKeys(context.Context, backendrpc.PutAccountKeysRequest) (backendrpc.PutAccountKeysResponse, error)
	GetAccountKeys(context.Context, backendrpc.GetAccountKeysRequest) (backendrpc.GetAccountKeysResponse, error)
	CreateInvite(context.Context, backendrpc.CreateInviteRequest) (backendrpc.CreateInviteResponse, error)
	GetInvite(context.Context, backendrpc.GetInviteRequest) (backendrpc.GetInviteResponse, error)
	AcceptInvite(context.Context, backendrpc.AcceptInviteRequest) (backendrpc.AcceptInviteResponse, error)
	ListPendingAcceptances(context.Context, backendrpc.ListPendingAcceptancesRequest) (backendrpc.ListPendingAcceptancesResponse, error)
	PutKeyWraps(context.Context, backendrpc.PutKeyWrapsRequest) (backendrpc.PutKeyWrapsResponse, error)
	GetMyKeyWraps(context.Context, backendrpc.GetMyKeyWrapsRequest) (backendrpc.GetMyKeyWrapsResponse, error)
	ListMembers(context.Context, backendrpc.ListMembersRequest) (backendrpc.ListMembersResponse, error)
	RemoveMember(context.Context, backendrpc.RemoveMemberRequest) (backendrpc.RemoveMemberResponse, error)
	RevokeInvite(context.Context, backendrpc.RevokeInviteRequest) (backendrpc.RevokeInviteResponse, error)
	ListSharedWorkspaces(context.Context, backendrpc.ListSharedWorkspacesRequest) (backendrpc.ListSharedWorkspacesResponse, error)
}

// RegisterSharingServiceServer installs the hand-written cashflux.v2.Sharing
// service descriptor, using the same JSON codec as BlobSync.
func RegisterSharingServiceServer(reg grpc.ServiceRegistrar, srv *SharingService) {
	reg.RegisterService(&grpc.ServiceDesc{
		ServiceName: "cashflux.v2.Sharing",
		HandlerType: (*sharingServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "PutAccountKeys", Handler: sharingPutAccountKeysHandler},
			{MethodName: "GetAccountKeys", Handler: sharingGetAccountKeysHandler},
			{MethodName: "CreateInvite", Handler: sharingCreateInviteHandler},
			{MethodName: "GetInvite", Handler: sharingGetInviteHandler},
			{MethodName: "AcceptInvite", Handler: sharingAcceptInviteHandler},
			{MethodName: "ListPendingAcceptances", Handler: sharingListPendingAcceptancesHandler},
			{MethodName: "PutKeyWraps", Handler: sharingPutKeyWrapsHandler},
			{MethodName: "GetMyKeyWraps", Handler: sharingGetMyKeyWrapsHandler},
			{MethodName: "ListMembers", Handler: sharingListMembersHandler},
			{MethodName: "RemoveMember", Handler: sharingRemoveMemberHandler},
			{MethodName: "RevokeInvite", Handler: sharingRevokeInviteHandler},
			{MethodName: "ListSharedWorkspaces", Handler: sharingListSharedWorkspacesHandler},
		},
		Metadata: "cashflux.proto",
	}, srv)
}

func sharingPutAccountKeysHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.PutAccountKeysRequest, backendrpc.PutAccountKeysResponse](s, c, d, i, backendrpc.MethodSharingPutAccountKeys, s.(sharingServer).PutAccountKeys)
}

func sharingGetAccountKeysHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.GetAccountKeysRequest, backendrpc.GetAccountKeysResponse](s, c, d, i, backendrpc.MethodSharingGetAccountKeys, s.(sharingServer).GetAccountKeys)
}

func sharingCreateInviteHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.CreateInviteRequest, backendrpc.CreateInviteResponse](s, c, d, i, backendrpc.MethodSharingCreateInvite, s.(sharingServer).CreateInvite)
}

func sharingGetInviteHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.GetInviteRequest, backendrpc.GetInviteResponse](s, c, d, i, backendrpc.MethodSharingGetInvite, s.(sharingServer).GetInvite)
}

func sharingAcceptInviteHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.AcceptInviteRequest, backendrpc.AcceptInviteResponse](s, c, d, i, backendrpc.MethodSharingAcceptInvite, s.(sharingServer).AcceptInvite)
}

func sharingListPendingAcceptancesHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.ListPendingAcceptancesRequest, backendrpc.ListPendingAcceptancesResponse](s, c, d, i, backendrpc.MethodSharingListPendingAcceptances, s.(sharingServer).ListPendingAcceptances)
}

func sharingPutKeyWrapsHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.PutKeyWrapsRequest, backendrpc.PutKeyWrapsResponse](s, c, d, i, backendrpc.MethodSharingPutKeyWraps, s.(sharingServer).PutKeyWraps)
}

func sharingGetMyKeyWrapsHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.GetMyKeyWrapsRequest, backendrpc.GetMyKeyWrapsResponse](s, c, d, i, backendrpc.MethodSharingGetMyKeyWraps, s.(sharingServer).GetMyKeyWraps)
}

func sharingListMembersHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.ListMembersRequest, backendrpc.ListMembersResponse](s, c, d, i, backendrpc.MethodSharingListMembers, s.(sharingServer).ListMembers)
}

func sharingRemoveMemberHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.RemoveMemberRequest, backendrpc.RemoveMemberResponse](s, c, d, i, backendrpc.MethodSharingRemoveMember, s.(sharingServer).RemoveMember)
}

func sharingRevokeInviteHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.RevokeInviteRequest, backendrpc.RevokeInviteResponse](s, c, d, i, backendrpc.MethodSharingRevokeInvite, s.(sharingServer).RevokeInvite)
}

func sharingListSharedWorkspacesHandler(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
	return blobSyncUnary[backendrpc.ListSharedWorkspacesRequest, backendrpc.ListSharedWorkspacesResponse](s, c, d, i, backendrpc.MethodSharingListSharedWorkspaces, s.(sharingServer).ListSharedWorkspaces)
}
