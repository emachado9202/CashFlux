// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// bankFeedRPC calls the cashflux.v2.BankFeed service over the services worker
// with the signed-in session, like sharingRPC.
type bankFeedRPC struct{}

var _ bankFeedServer = bankFeedRPC{}

func (bankFeedRPC) Status(ctx context.Context, req backendrpc.BankFeedStatusRequest) (backendrpc.BankFeedStatusResponse, error) {
	return sharingCall[backendrpc.BankFeedStatusRequest, backendrpc.BankFeedStatusResponse](ctx, backendrpc.MethodBankFeedStatus, req)
}

func (bankFeedRPC) SetInboxKey(ctx context.Context, req backendrpc.SetBankInboxKeyRequest) (backendrpc.SetBankInboxKeyResponse, error) {
	return sharingCall[backendrpc.SetBankInboxKeyRequest, backendrpc.SetBankInboxKeyResponse](ctx, backendrpc.MethodBankFeedSetInboxKey, req)
}

func (bankFeedRPC) StartLink(ctx context.Context, req backendrpc.StartBankLinkRequest) (backendrpc.StartBankLinkResponse, error) {
	return sharingCall[backendrpc.StartBankLinkRequest, backendrpc.StartBankLinkResponse](ctx, backendrpc.MethodBankFeedStartLink, req)
}

func (bankFeedRPC) CompleteLink(ctx context.Context, req backendrpc.CompleteBankLinkRequest) (backendrpc.CompleteBankLinkResponse, error) {
	return sharingCall[backendrpc.CompleteBankLinkRequest, backendrpc.CompleteBankLinkResponse](ctx, backendrpc.MethodBankFeedCompleteLink, req)
}

func (bankFeedRPC) PullInbox(ctx context.Context, req backendrpc.PullBankInboxRequest) (backendrpc.PullBankInboxResponse, error) {
	return sharingCall[backendrpc.PullBankInboxRequest, backendrpc.PullBankInboxResponse](ctx, backendrpc.MethodBankFeedPullInbox, req)
}

func (bankFeedRPC) AckInbox(ctx context.Context, req backendrpc.AckBankInboxRequest) (backendrpc.AckBankInboxResponse, error) {
	return sharingCall[backendrpc.AckBankInboxRequest, backendrpc.AckBankInboxResponse](ctx, backendrpc.MethodBankFeedAckInbox, req)
}

func (bankFeedRPC) RefreshNow(ctx context.Context, req backendrpc.RefreshBankNowRequest) (backendrpc.RefreshBankNowResponse, error) {
	return sharingCall[backendrpc.RefreshBankNowRequest, backendrpc.RefreshBankNowResponse](ctx, backendrpc.MethodBankFeedRefreshNow, req)
}

func (bankFeedRPC) Disconnect(ctx context.Context, req backendrpc.DisconnectBankRequest) (backendrpc.DisconnectBankResponse, error) {
	return sharingCall[backendrpc.DisconnectBankRequest, backendrpc.DisconnectBankResponse](ctx, backendrpc.MethodBankFeedDisconnect, req)
}
