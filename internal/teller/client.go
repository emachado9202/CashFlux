// SPDX-License-Identifier: MIT

// Package teller is the server's client for the Teller.io bank-data API
// (docs/TELLER_BANK_FEED.md). It fetches accounts, transactions and balances
// over mutual TLS, removes enrollments, verifies the signatures Teller Connect
// returns, and authenticates Teller's webhooks. The wire types come from
// internal/bankfeed, which turns them into CashFlux records.
//
// Access tokens are sent only as the HTTP Basic username and never appear in
// errors or logs.
package teller

import (
	"context"
	"crypto/tls"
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

// DefaultBaseURL is Teller's API endpoint for every environment.
const DefaultBaseURL = "https://api.teller.io"

const (
	// defaultTimeout bounds one HTTP attempt. Teller's first transactions call
	// on a large account can be slow, so this is generous.
	defaultTimeout = 60 * time.Second
	// defaultPageSize is the transactions page size when TxnQuery.Count is 0.
	defaultPageSize = 250
	// maxPages caps transaction pagination so a misbehaving server cannot loop
	// the client forever (defaultPageSize × maxPages rows at most).
	maxPages = 400
	// maxBodyBytes caps how much of any response is read.
	maxBodyBytes = 32 << 20
	// retryBackoff is the wait before the single retry of a timeout or 5xx.
	retryBackoff = 3 * time.Second
	// rateLimitBackoff is the wait before retrying a 429 without Retry-After.
	rateLimitBackoff = 5 * time.Second
	// maxBackoff caps any wait, including one asked for by Retry-After.
	maxBackoff = 30 * time.Second
)

// ErrTooManyPages means transaction pagination hit its safety cap before the
// requested range was complete. The result would be partial, so none is
// returned: a partial history could make the importer drop pending rows.
var ErrTooManyPages = errors.New("teller: too many transaction pages")

// ErrPaginationStalled means a transactions page brought no new rows (or no
// id to continue from) before the history ended, so following from_id would
// loop. As with ErrTooManyPages, no partial result is returned.
var ErrPaginationStalled = errors.New("teller: transaction pagination made no progress")

// Sleeper waits for d or until ctx is done, returning ctx.Err() in that case.
type Sleeper func(ctx context.Context, d time.Duration) error

// Config configures a Client.
type Config struct {
	// BaseURL is the API root; empty means DefaultBaseURL.
	BaseURL string
	// CertPEM and KeyPEM are the application's client certificate and private
	// key, required by Teller's development and production environments. Both
	// empty means no client certificate (sandbox). One without the other is an
	// error.
	CertPEM []byte
	KeyPEM  []byte
	// HTTPClient is an optional base client. When a certificate is configured
	// the client is copied and its *http.Transport cloned with the certificate
	// added, keeping its other TLS settings (such as RootCAs); a transport of
	// another type cannot carry the certificate and is an error. The caller's
	// client is never modified.
	HTTPClient *http.Client
	// Timeout bounds one HTTP attempt; zero keeps HTTPClient's own timeout, or
	// uses a 60-second default when that is zero too.
	Timeout time.Duration
	// Sleep waits between retries; nil uses a real, context-aware timer.
	Sleep Sleeper
	// Logger receives retry diagnostics; nil uses slog.Default().
	Logger *slog.Logger
}

// Client calls the Teller API. It is safe for concurrent use.
type Client struct {
	baseURL string
	http    *http.Client
	sleep   Sleeper
	log     *slog.Logger
}

// New builds a Client from cfg, loading the mTLS certificate when one is given.
func New(cfg Config) (*Client, error) {
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = DefaultBaseURL
	}
	if _, err := url.Parse(base); err != nil {
		return nil, fmt.Errorf("teller: base URL: %w", err)
	}

	httpClient, err := buildHTTPClient(cfg)
	if err != nil {
		return nil, err
	}

	sleep := cfg.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Client{
		baseURL: base,
		http:    httpClient,
		sleep:   sleep,
		log:     logger.With(slog.String("component", "teller")),
	}, nil
}

// buildHTTPClient copies the configured client (or makes one) and attaches the
// client certificate and timeout.
func buildHTTPClient(cfg Config) (*http.Client, error) {
	var c http.Client
	if cfg.HTTPClient != nil {
		c = *cfg.HTTPClient
	}
	if cfg.Timeout > 0 {
		c.Timeout = cfg.Timeout
	} else if c.Timeout == 0 {
		c.Timeout = defaultTimeout
	}

	hasCert, hasKey := len(cfg.CertPEM) > 0, len(cfg.KeyPEM) > 0
	if hasCert != hasKey {
		return nil, errors.New("teller: client certificate and private key must be given together")
	}
	if !hasCert {
		return &c, nil
	}

	cert, err := tls.X509KeyPair(cfg.CertPEM, cfg.KeyPEM)
	if err != nil {
		return nil, fmt.Errorf("teller: load client certificate: %w", err)
	}
	var transport *http.Transport
	switch t := c.Transport.(type) {
	case nil:
		transport = http.DefaultTransport.(*http.Transport).Clone()
	case *http.Transport:
		transport = t.Clone()
	default:
		return nil, fmt.Errorf("teller: cannot attach a client certificate to transport %T", c.Transport)
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if transport.TLSClientConfig != nil {
		tlsConfig = transport.TLSClientConfig.Clone()
	}
	tlsConfig.Certificates = []tls.Certificate{cert}
	transport.TLSClientConfig = tlsConfig
	c.Transport = transport
	return &c, nil
}

// Accounts lists the accounts the access token's enrollment can see
// (GET /accounts).
func (c *Client) Accounts(ctx context.Context, token string) ([]bankfeed.TellerAccount, error) {
	body, err := c.do(ctx, http.MethodGet, "/accounts", nil, token)
	if err != nil {
		return nil, fmt.Errorf("teller: list accounts: %w", err)
	}
	accounts, err := bankfeed.DecodeAccounts(body)
	if err != nil {
		return nil, fmt.Errorf("teller: list accounts: %w", err)
	}
	return accounts, nil
}

// Balance fetches one account's balances (GET /accounts/:id/balances).
func (c *Client) Balance(ctx context.Context, token, accountID string) (bankfeed.TellerBalance, error) {
	if accountID == "" {
		return bankfeed.TellerBalance{}, errors.New("teller: balance: account id is empty")
	}
	body, err := c.do(ctx, http.MethodGet, "/accounts/"+url.PathEscape(accountID)+"/balances", nil, token)
	if err != nil {
		return bankfeed.TellerBalance{}, fmt.Errorf("teller: balance of %s: %w", accountID, err)
	}
	balance, err := bankfeed.DecodeBalance(body)
	if err != nil {
		return bankfeed.TellerBalance{}, fmt.Errorf("teller: balance of %s: %w", accountID, err)
	}
	return balance, nil
}

// DeleteEnrollment removes the application's access to the token's whole
// enrollment (DELETE /accounts). The token stops working afterwards.
func (c *Client) DeleteEnrollment(ctx context.Context, token string) error {
	if _, err := c.do(ctx, http.MethodDelete, "/accounts", nil, token); err != nil {
		return fmt.Errorf("teller: delete enrollment: %w", err)
	}
	return nil
}

// TxnQuery narrows a transactions fetch. Zero values mean "no limit".
type TxnQuery struct {
	// StartDate and EndDate are inclusive calendar days; only the date part is
	// used.
	StartDate time.Time
	EndDate   time.Time
	// Count is the page size asked of Teller; zero uses 250. It is not a cap
	// on the total: Transactions fetches every page in range.
	Count int
}

// Transactions fetches every transaction of one account in q's date range,
// newest first, following Teller's from_id pagination until a page comes back
// empty or ends older than q.StartDate. A short page is not taken as the end,
// because Teller may return fewer rows than asked for; that costs one extra
// request per fetch. Rows are de-duplicated by id and filtered to the range
// client-side as well. Rather than a partial history it returns
// ErrTooManyPages if pagination does not end, or ErrPaginationStalled if a
// page brings nothing new.
func (c *Client) Transactions(ctx context.Context, token, accountID string, q TxnQuery) ([]bankfeed.TellerTransaction, error) {
	if accountID == "" {
		return nil, errors.New("teller: transactions: account id is empty")
	}
	pageSize := q.Count
	if pageSize <= 0 {
		pageSize = defaultPageSize
	}
	start, end := dayOf(q.StartDate), dayOf(q.EndDate)
	path := "/accounts/" + url.PathEscape(accountID) + "/transactions"

	var (
		out    []bankfeed.TellerTransaction
		seen   = make(map[string]bool) // every id Teller returned, in range or not
		fromID string
	)
	for page := 0; page < maxPages; page++ {
		params := url.Values{"count": {strconv.Itoa(pageSize)}}
		if !start.IsZero() {
			params.Set("start_date", start.Format(time.DateOnly))
		}
		if !end.IsZero() {
			params.Set("end_date", end.Format(time.DateOnly))
		}
		if fromID != "" {
			params.Set("from_id", fromID)
		}
		body, err := c.do(ctx, http.MethodGet, path, params, token)
		if err != nil {
			return nil, fmt.Errorf("teller: transactions of %s: %w", accountID, err)
		}
		rows, err := bankfeed.DecodeTransactions(body)
		if err != nil {
			return nil, fmt.Errorf("teller: transactions of %s: %w", accountID, err)
		}

		if len(rows) == 0 {
			return out, nil
		}
		fresh := 0
		for _, row := range rows {
			if seen[row.ID] {
				continue
			}
			seen[row.ID] = true
			fresh++
			if inRange(row, start, end) {
				out = append(out, row)
			}
		}
		last := rows[len(rows)-1]
		if olderThan(last, start) {
			return out, nil
		}
		if fresh == 0 || last.ID == "" {
			return nil, fmt.Errorf("teller: transactions of %s: %w", accountID, ErrPaginationStalled)
		}
		fromID = last.ID
	}
	return nil, fmt.Errorf("teller: transactions of %s: %w (stopped after %d)", accountID, ErrTooManyPages, maxPages)
}

// dayOf truncates t to its calendar day, keeping the zero time zero.
func dayOf(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// inRange reports whether row's date lies within [start, end]. A row whose
// date cannot be read is kept so the importer, not the client, decides.
func inRange(row bankfeed.TellerTransaction, start, end time.Time) bool {
	day, err := row.Day()
	if err != nil {
		return true
	}
	if !start.IsZero() && day.Before(start) {
		return false
	}
	if !end.IsZero() && day.After(end) {
		return false
	}
	return true
}

// olderThan reports whether row is dated strictly before start.
func olderThan(row bankfeed.TellerTransaction, start time.Time) bool {
	if start.IsZero() {
		return false
	}
	day, err := row.Day()
	return err == nil && day.Before(start)
}

// do sends one request, retrying once on a timeout, a 5xx or a 429, and
// returns the success body. Failures are *APIError for HTTP answers.
func (c *Client) do(ctx context.Context, method, path string, params url.Values, token string) ([]byte, error) {
	if token == "" {
		return nil, errors.New("access token is empty")
	}
	target := c.baseURL + path
	if len(params) > 0 {
		target += "?" + params.Encode()
	}

	const attempts = 2
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		body, wait, err := c.attempt(ctx, method, target, token)
		if err == nil {
			return body, nil
		}
		lastErr = err
		if wait == 0 || attempt == attempts || ctx.Err() != nil {
			break
		}
		c.log.WarnContext(ctx, "teller request failed, retrying",
			slog.String("method", method), slog.String("path", path),
			slog.Duration("wait", wait), slog.String("error", err.Error()))
		if err := c.sleep(ctx, wait); err != nil {
			return nil, fmt.Errorf("waiting to retry: %w", err)
		}
	}
	return nil, lastErr
}

// attempt performs one HTTP exchange. wait is how long to back off before a
// retry, or zero when the failure is not worth retrying.
func (c *Client) attempt(ctx context.Context, method, target, token string) (body []byte, wait time.Duration, err error) {
	req, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("build request: %w", err)
	}
	req.SetBasicAuth(token, "")
	req.Header.Set("Accept", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		if isTimeout(err) && ctx.Err() == nil {
			return nil, retryBackoff, fmt.Errorf("send request: %w", err)
		}
		return nil, 0, fmt.Errorf("send request: %w", err)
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
