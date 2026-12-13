// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
	"github.com/monstercameron/CashFlux/internal/teller"
)

// tellerClient adapts internal/teller to the bank feed's tellerAPI.
type tellerClient struct {
	client        *teller.Client
	env           string
	signingKey    string
	webhookSecret string
}

// NewBankFeed builds the bank feed's service from cfg. It returns a service
// that answers as switched off when cfg configures no Teller application.
func NewBankFeed(cfg Config, store *Store) (*BankFeedService, error) {
	if !cfg.Teller.Enabled() {
		return newBankFeedService(store, cfg, nil), nil
	}
	tc := teller.Config{BaseURL: cfg.Teller.BaseURL, Timeout: 60 * time.Second, Logger: cfg.Logger}
	if cfg.Teller.CertFile != "" {
		cert, err := os.ReadFile(cfg.Teller.CertFile)
		if err != nil {
			return nil, fmt.Errorf("server: read teller certificate: %w", err)
		}
		key, err := os.ReadFile(cfg.Teller.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("server: read teller private key: %w", err)
		}
		tc.CertPEM, tc.KeyPEM = cert, key
	}
	client, err := teller.New(tc)
	if err != nil {
		return nil, fmt.Errorf("server: teller client: %w", err)
	}
	api := &tellerClient{client: client, env: cfg.Teller.Env, signingKey: cfg.Teller.SigningKey, webhookSecret: cfg.Teller.WebhookSecret}
	return newBankFeedService(store, cfg, api), nil
}

func (t *tellerClient) Accounts(ctx context.Context, token string) ([]bankfeed.TellerAccount, error) {
	return t.client.Accounts(ctx, token)
}

func (t *tellerClient) Transactions(ctx context.Context, token, accountID string, from, to time.Time) ([]bankfeed.TellerTransaction, error) {
	return t.client.Transactions(ctx, token, accountID, teller.TxnQuery{StartDate: from, EndDate: to})
}

func (t *tellerClient) Balance(ctx context.Context, token, accountID string) (bankfeed.TellerBalance, error) {
	return t.client.Balance(ctx, token, accountID)
}

func (t *tellerClient) DeleteEnrollment(ctx context.Context, token string) error {
	return t.client.DeleteEnrollment(ctx, token)
}

func (t *tellerClient) VerifyConnect(signatures []string, nonce, accessToken, userID, enrollmentID string) error {
	return teller.VerifyConnectSignatures(t.signingKey, signatures, nonce, accessToken, userID, enrollmentID, t.env)
}

func (t *tellerClient) VerifyWebhook(header string, body []byte, now time.Time) (tellerWebhook, error) {
	if err := teller.VerifyWebhook(t.webhookSecret, header, body, now); err != nil {
		return tellerWebhook{}, err
	}
	hook, err := teller.ParseWebhook(body)
	if err != nil {
		return tellerWebhook{}, err
	}
	out := tellerWebhook{Type: hook.Type}
	switch hook.Type {
	case teller.EventEnrollmentDisconnected:
		p, err := hook.EnrollmentDisconnected()
		if err != nil {
			return tellerWebhook{}, err
		}
		out.EnrollmentID, out.Reason = p.EnrollmentID, p.Reason
	case teller.EventTransactionsProcessed:
		p, err := hook.TransactionsProcessed()
		if err != nil {
			return tellerWebhook{}, err
		}
		for _, txn := range p.Transactions {
			out.AccountIDs = append(out.AccountIDs, txn.AccountID)
		}
	}
	return out, nil
}

func (t *tellerClient) Classify(err error) (bankFetchError, string) {
	var apiErr *teller.APIError
	reason := ""
	if errors.As(err, &apiErr) {
		reason = strings.TrimPrefix(apiErr.Code, "enrollment.")
	}
	switch {
	case teller.IsDisconnected(err):
		return bankFetchDisconnected, reason
	case teller.IsAccountClosed(err):
		return bankFetchAccountClosed, reason
	default:
		return bankFetchFailed, reason
	}
}
