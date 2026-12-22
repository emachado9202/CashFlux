// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/plaid"
)

// plaidClient adapts internal/plaid to the bank feed's plaidAPI.
type plaidClient struct {
	client   *plaid.Client
	verifier *plaid.Verifier
}

// NewBankFeed builds the bank feed's service from cfg. It returns a service
// that answers as switched off when cfg configures no Plaid credentials.
func NewBankFeed(cfg Config, store *Store) (*BankFeedService, error) {
	push, err := NewPushService(store, cfg)
	if err != nil {
		return nil, fmt.Errorf("server: push notifications: %w", err)
	}
	if !cfg.Plaid.Enabled() {
		svc := newBankFeedService(store, cfg, nil)
		svc.push = push
		return svc, nil
	}
	if err := cfg.Plaid.validate(cfg.MasterKey); err != nil {
		return nil, err
	}
	client, err := plaid.New(plaid.Config{BaseURL: cfg.Plaid.apiBaseURL(), ClientID: cfg.Plaid.ClientID, Secret: cfg.Plaid.Secret,
		Timeout: 60 * time.Second, Logger: cfg.Logger})
	if err != nil {
		return nil, fmt.Errorf("server: plaid client: %w", err)
	}
	api := &plaidClient{client: client, verifier: plaid.NewVerifier(client.WebhookVerificationKey)}
	svc := newBankFeedService(store, cfg, api)
	svc.push = push
	return svc, nil
}

func (p *plaidClient) CreateLinkToken(ctx context.Context, req plaid.LinkTokenRequest) (plaid.LinkToken, error) {
	return p.client.CreateLinkToken(ctx, req)
}

func (p *plaidClient) ExchangePublicToken(ctx context.Context, publicToken string) (plaid.Exchange, error) {
	return p.client.ExchangePublicToken(ctx, publicToken)
}

func (p *plaidClient) Accounts(ctx context.Context, accessToken string) (bankfeed.AccountsResponse, error) {
	return p.client.Accounts(ctx, accessToken)
}

func (p *plaidClient) Sync(ctx context.Context, accessToken, cursor string) (plaid.SyncResult, error) {
	return p.client.Sync(ctx, accessToken, cursor)
}

func (p *plaidClient) RemoveItem(ctx context.Context, accessToken string) error {
	return p.client.RemoveItem(ctx, accessToken)
}

func (p *plaidClient) VerifyWebhook(ctx context.Context, header string, body []byte, now time.Time) error {
	return p.verifier.Verify(ctx, header, body, now)
}
