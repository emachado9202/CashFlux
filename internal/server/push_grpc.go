// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc"
)

type pushServer interface {
	Config(context.Context, backendrpc.PushConfigRequest) (backendrpc.PushConfigResponse, error)
	Subscribe(context.Context, backendrpc.PushSubscribeRequest) (backendrpc.PushSubscribeResponse, error)
	Unsubscribe(context.Context, backendrpc.PushUnsubscribeRequest) (backendrpc.PushUnsubscribeResponse, error)
	Test(context.Context, backendrpc.PushTestRequest) (backendrpc.PushTestResponse, error)
}

// RegisterPushServiceServer installs the hand-written cashflux.v2.Push
// service descriptor, using the same JSON codec as BlobSync.
func RegisterPushServiceServer(reg grpc.ServiceRegistrar, srv *PushService) {
	reg.RegisterService(&grpc.ServiceDesc{
		ServiceName: "cashflux.v2.Push",
		HandlerType: (*pushServer)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Config", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodPushConfig, s.(pushServer).Config)
			}},
			{MethodName: "Subscribe", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodPushSubscribe, s.(pushServer).Subscribe)
			}},
			{MethodName: "Unsubscribe", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodPushUnsubscribe, s.(pushServer).Unsubscribe)
			}},
			{MethodName: "Test", Handler: func(s any, c context.Context, d func(any) error, i grpc.UnaryServerInterceptor) (any, error) {
				return blobSyncUnary(s, c, d, i, backendrpc.MethodPushTest, s.(pushServer).Test)
			}},
		},
		Metadata: "cashflux.proto",
	}, srv)
}
