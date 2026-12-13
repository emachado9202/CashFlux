// SPDX-License-Identifier: MIT

// Package plaid is the server's client for Plaid's bank-data API
// (docs/BANK_FEED_PLAID.md). It opens Link sessions, exchanges the public
// token Link returns for an access token, follows an Item's transaction
// changes with /transactions/sync, reads accounts and balances with the free
// /accounts/get, removes Items, and verifies Plaid's webhooks. The wire types
// come from internal/bankfeed, which turns them into CashFlux records.
//
// The client id and secret travel only in request headers, and access, public
// and link tokens never appear in errors or logs.
package plaid

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// Plaid environments and their API addresses.
const (
	EnvSandbox    = "sandbox"
	EnvProduction = "production"

	SandboxURL    = "https://sandbox.plaid.com"
	ProductionURL = "https://production.plaid.com"
)

const (
	// defaultTimeout bounds one HTTP attempt. A first sync page of a large
	// history can be slow, so this is generous.
	defaultTimeout = 60 * time.Second
	// maxBodyBytes caps how much of any response is read.
	maxBodyBytes = 32 << 20
	// retryBackoff is the wait before the single retry of a timeout or 5xx.
	retryBackoff = 3 * time.Second
	// rateLimitBackoff is the wait before retrying a 429 without Retry-After.
	rateLimitBackoff = 5 * time.Second
	// maxBackoff caps any wait, including one asked for by Retry-After.
	maxBackoff = 30 * time.Second
)

// BaseURL is the API address of a Plaid environment, or "" for an unknown one.
func BaseURL(env string) string {
	switch env {
	case EnvSandbox:
		return SandboxURL
	case EnvProduction:
		return ProductionURL
	default:
		return ""
	}
}

// Sleeper waits for d or until ctx is done, returning ctx.Err() in that case.
type Sleeper func(ctx context.Context, d time.Duration) error

// Config configures a Client.
type Config struct {
	// BaseURL is the API root, such as SandboxURL. Required.
	BaseURL string
	// ClientID and Secret are the team's Plaid credentials. Required.
	ClientID string
	Secret   string
	// HTTPClient is an optional base client; it is copied, never modified.
	HTTPClient *http.Client
	// Timeout bounds one HTTP attempt; zero keeps HTTPClient's own timeout, or
	// uses a 60-second default when that is zero too.
	Timeout time.Duration
	// Sleep waits between retries; nil uses a real, context-aware timer.
	Sleep Sleeper
	// Logger receives retry diagnostics; nil uses slog.Default().
	Logger *slog.Logger
}

// Client calls the Plaid API. It is safe for concurrent use.
type Client struct {
	baseURL  string
	clientID string
	secret   string
	http     *http.Client
	sleep    Sleeper
	log      *slog.Logger
}

// New builds a Client from cfg.
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, errors.New("plaid: base URL is empty")
	}
	if u, err := url.Parse(base); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("plaid: base URL %q is not an absolute URL", base)
	}
	if strings.TrimSpace(cfg.ClientID) == "" || strings.TrimSpace(cfg.Secret) == "" {
		return nil, errors.New("plaid: client id and secret are required")
	}
	var hc http.Client
	if cfg.HTTPClient != nil {
		hc = *cfg.HTTPClient
	}
	if cfg.Timeout > 0 {
		hc.Timeout = cfg.Timeout
	} else if hc.Timeout == 0 {
		hc.Timeout = defaultTimeout
	}
	sleep := cfg.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{baseURL: base, clientID: cfg.ClientID, secret: cfg.Secret, http: &hc, sleep: sleep,
		log: logger.With(slog.String("component", "plaid"))}, nil
}

// LinkTokenRequest describes a Link session.
type LinkTokenRequest struct {
	// ClientName is the app name Link shows; Plaid allows 30 characters.
	ClientName string
	// ClientUserID identifies the end user to Plaid. It must be opaque: never
	// an email address or a name.
	ClientUserID string
	// WebhookURL receives Plaid's notices about the Item; empty for none.
	WebhookURL string
	// AccessToken, when set, opens Link in update mode to repair that Item;
	// no products are asked for and no new Item is created.
	AccessToken string
	// DaysRequested is how much transaction history a new Item asks for.
	DaysRequested int
}

// LinkToken is a Link session's token.
type LinkToken struct {
	Token      string
	Expiration time.Time
}

// maxClientNameLen is Plaid's limit on client_name.
const maxClientNameLen = 30

// CreateLinkToken opens a Link session (/link/token/create).
func (c *Client) CreateLinkToken(ctx context.Context, req LinkTokenRequest) (LinkToken, error) {
	if strings.TrimSpace(req.ClientUserID) == "" {
		return LinkToken{}, errors.New("plaid: link token: client user id is empty")
	}
	name := req.ClientName
	if len(name) > maxClientNameLen {
		name = name[:maxClientNameLen]
	}
	body := map[string]any{
		"client_name":   name,
		"language":      "en",
		"country_codes": []string{"US"},
		"user":          map[string]string{"client_user_id": req.ClientUserID},
	}
	if req.WebhookURL != "" {
		body["webhook"] = req.WebhookURL
	}
	if req.AccessToken != "" {
		body["access_token"] = req.AccessToken
	} else {
		body["products"] = []string{"transactions"}
		if req.DaysRequested > 0 {
			body["transactions"] = map[string]int{"days_requested": req.DaysRequested}
		}
	}
	var resp struct {
		LinkToken  string    `json:"link_token"`
		Expiration time.Time `json:"expiration"`
	}
	if err := c.call(ctx, "/link/token/create", body, &resp); err != nil {
		return LinkToken{}, fmt.Errorf("plaid: create link token: %w", err)
	}
	if resp.LinkToken == "" {
		return LinkToken{}, errors.New("plaid: create link token: no token in the answer")
	}
	return LinkToken{Token: resp.LinkToken, Expiration: resp.Expiration}, nil
}

// Exchange is what /item/public_token/exchange returns.
type Exchange struct {
	AccessToken string
	ItemID      string
}

// ExchangePublicToken trades the public token Link returned for the Item's
// access token (/item/public_token/exchange). A public token lives 30 minutes
// and can be exchanged once.
func (c *Client) ExchangePublicToken(ctx context.Context, publicToken string) (Exchange, error) {
	if strings.TrimSpace(publicToken) == "" {
		return Exchange{}, errors.New("plaid: exchange: public token is empty")
	}
	var resp struct {
		AccessToken string `json:"access_token"`
		ItemID      string `json:"item_id"`
	}
	if err := c.call(ctx, "/item/public_token/exchange", map[string]string{"public_token": publicToken}, &resp); err != nil {
		return Exchange{}, fmt.Errorf("plaid: exchange public token: %w", err)
	}
	if resp.AccessToken == "" || resp.ItemID == "" {
		return Exchange{}, errors.New("plaid: exchange public token: incomplete answer")
	}
	return Exchange{AccessToken: resp.AccessToken, ItemID: resp.ItemID}, nil
}

// Accounts reads an Item's accounts and balances (/accounts/get, which is
// free; the billed /accounts/balance/get is never used). Balances may be
// cached by Plaid.
func (c *Client) Accounts(ctx context.Context, accessToken string) (bankfeed.AccountsResponse, error) {
	var resp bankfeed.AccountsResponse
	if err := c.callToken(ctx, "/accounts/get", accessToken, nil, &resp); err != nil {
		return bankfeed.AccountsResponse{}, fmt.Errorf("plaid: accounts: %w", err)
	}
	return resp, nil
}

// RemoveItem removes the Item (/item/remove); its access token stops working.
// On Plaid's Trial plan a removed Item still counts against the limit.
func (c *Client) RemoveItem(ctx context.Context, accessToken string) error {
	if err := c.callToken(ctx, "/item/remove", accessToken, nil, nil); err != nil {
		return fmt.Errorf("plaid: remove item: %w", err)
	}
	return nil
}

// callToken is call with the access token added to the body.
func (c *Client) callToken(ctx context.Context, path, accessToken string, extra map[string]any, out any) error {
	if strings.TrimSpace(accessToken) == "" {
		return errors.New("access token is empty")
	}
	body := map[string]any{"access_token": accessToken}
	for k, v := range extra {
		body[k] = v
	}
	return c.call(ctx, path, body, out)
}

// call POSTs body as JSON to path, retrying once on a timeout, a 5xx or a
// 429, and decodes a success answer into out when out is not nil. Failures
// are *APIError for HTTP answers.
func (c *Client) call(ctx context.Context, path string, body any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode request: %w", err)
	}
	const attempts = 2
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		respBody, wait, err := c.attempt(ctx, path, payload)
		if err == nil {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(respBody, out); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
			return nil
		}
		lastErr = err
		if wait == 0 || attempt == attempts || ctx.Err() != nil {
			break
		}
		c.log.WarnContext(ctx, "plaid request failed, retrying",
			slog.String("path", path), slog.Duration("wait", wait), slog.String("error", err.Error()))
		if err := c.sleep(ctx, wait); err != nil {
			return fmt.Errorf("waiting to retry: %w", err)
		}
	}
	return lastErr
}

// attempt performs one HTTP exchange. wait is how long to back off before a
// retry, or zero when the failure is not worth retrying.
func (c *Client) attempt(ctx context.Context, path string, payload []byte) (body []byte, wait time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return nil, 0, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("PLAID-CLIENT-ID", c.clientID)
	req.Header.Set("PLAID-SECRET", c.secret)

	resp, err := c.http.Do(req)
	if err != nil {
		if isTimeout(err) && ctx.Err() == nil {
			return nil, retryBackoff, fmt.Errorf("send request: %w", stripURL(err))
		}
		return nil, 0, fmt.Errorf("send request: %w", stripURL(err))
	}
	defer resp.Body.Close()

	body, err = io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		if isTimeout(err) && ctx.Err() == nil {
			return nil, retryBackoff, fmt.Errorf("read response: %w", err)
		}
		return nil, 0, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return body, 0, nil
	}
	apiErr := newAPIError(resp.StatusCode, body)
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
		return nil, retryAfter(resp.Header.Get("Retry-After")), apiErr
	case resp.StatusCode >= 500:
		return nil, retryBackoff, apiErr
	default:
		return nil, 0, apiErr
	}
}

// stripURL keeps a transport error's cause but not the request it wrapped.
func stripURL(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err
	}
	return err
}

// retryAfter reads a Retry-After header given in seconds, falling back to the
// default rate-limit wait and never exceeding maxBackoff.
func retryAfter(header string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(header))
	if err != nil || secs <= 0 {
		return rateLimitBackoff
	}
	return min(time.Duration(secs)*time.Second, maxBackoff)
}

// isTimeout reports whether err is a network or client timeout.
func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout())
}

// sleepContext is the production Sleeper.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
