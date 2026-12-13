// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc"
)

type bankFeedServer interface {
	Status(context.Context, backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error)
	SetInboxKey(context.Context, backendrpc.SetBankInboxKeyRequest) (backendrpc.SetBankInboxKeyResponse, error)
	StartLink(context.Context, backendrpc.StartBankLinkRequest) (backendrpc.StartBankLinkResponse, error)
	CompleteLink(context.Context, backendrpc.CompleteBankLinkRequest) (backendrpc.CompleteBankLinkResponse, error)
	PullInbox(context.Context, backendrpc.PullBankInboxRequest) (backendrpc.PullBankInboxResponse, error)
	AckInbox(context.Context, backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error)
	RefreshNow(context.Context, backendrpc.RefreshBankNowRequest) (backendrpc.RefreshBankNowResponse, error)
	Disconnect(context.Context, backendrpc.DisconnectBankRequest) (backendrpc.DisconnectBankResponse, error)
}

// RegisterBankFeedServiceServer installs the hand-written cashflux.v2.BankFeed
// service descriptor, using the same JSON codec as BlobSync.
func RegisterBankFeedServiceServer(reg grpc.ServiceRegistrar, srv *BankFeedService) {
	reg.RegisterService(&grpc.ServiceDesc{
		ServiceName: "cashflux.v2.BankFeed",
		HandlerType: (*bankFeedServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Status", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedStatus, s.(bankFeedServer).Status)
			}},
			{MethodName: "SetInboxKey", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedSetInboxKey, s.(bankFeedServer).SetInboxKey)
			}},
			{MethodName: "StartLink", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedStartLink, s.(bankFeedServer).StartLink)
			}},
			{MethodName: "CompleteLink", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedCompleteLink, s.(bankFeedServer).CompleteLink)
			}},
			{MethodName: "PullInbox", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedPullInbox, s.(bankFeedServer).PullInbox)
			}},
			{MethodName: "AckInbox", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedAckInbox, s.(bankFeedServer).AckInbox)
			}},
			{MethodName: "RefreshNow", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedRefreshNow, s.(bankFeedServer).RefreshNow)
			}},
			{MethodName: "Disconnect", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodBankFeedDisconnect, s.(bankFeedServer).Disconnect)
			}},
		},
		Metadata: "cashflux.proto",
	}, srv)
}
