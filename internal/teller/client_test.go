// SPDX-License-Identifier: MIT

package teller

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

const testToken = "token_secret_abc123"

// pki is a throwaway certificate authority with one server and one client
// certificate, generated per test.
type pki struct {
	pool          *x509.CertPool
	serverCert    tls.Certificate
	clientCertPEM []byte
	clientKeyPEM  []byte
}

func newPKI(t *testing.T) pki {
	t.Helper()
	caKey := mustKey(t)
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create ca: %v", err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse ca: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(ca)

	issue := func(serial int64, cn string, usage x509.ExtKeyUsage, ips []net.IP) ([]byte, []byte) {
		key := mustKey(t)
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
			IPAddresses:  ips,
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatalf("issue %s: %v", cn, err)
		}
		keyDER, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			t.Fatalf("marshal key: %v", err)
		}
		return pemBlock("CERTIFICATE", der), pemBlock("EC PRIVATE KEY", keyDER)
	}

	serverCertPEM, serverKeyPEM := issue(2, "server", x509.ExtKeyUsageServerAuth, []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback})
	serverCert, err := tls.X509KeyPair(serverCertPEM, serverKeyPEM)
	if err != nil {
		t.Fatalf("server key pair: %v", err)
	}
	clientCertPEM, clientKeyPEM := issue(3, "cashflux-app", x509.ExtKeyUsageClientAuth, nil)
	return pki{pool: pool, serverCert: serverCert, clientCertPEM: clientCertPEM, clientKeyPEM: clientKeyPEM}
}

func mustKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func pemBlock(kind string, der []byte) []byte {
	return []byte("-----BEGIN " + kind + "-----\n" + base64.StdEncoding.EncodeToString(der) + "\n-----END " + kind + "-----\n")
}

// quietLogger discards retry diagnostics in tests.
func quietLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

// recordingSleeper records the waits it was asked for without sleeping.
type recordingSleeper struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (r *recordingSleeper) sleep(ctx context.Context, d time.Duration) error {
	r.mu.Lock()
	r.waits = append(r.waits, d)
	r.mu.Unlock()
	return ctx.Err()
}

func newTestClient(t *testing.T, baseURL string, sleeper *recordingSleeper) *Client {
	t.Helper()
	cfg := Config{BaseURL: baseURL, Logger: quietLogger(), Timeout: 5 * time.Second}
	if sleeper != nil {
		cfg.Sleep = sleeper.sleep
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestMutualTLS(t *testing.T) {
	p := newPKI(t)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			http.Error(w, "no client certificate", http.StatusUnauthorized)
			return
		}
		if cn := r.TLS.PeerCertificates[0].Subject.CommonName; cn != "cashflux-app" {
			http.Error(w, "unexpected client "+cn, http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `[{"id":"acc_1","name":"Checking","type":"depository"}]`)
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{p.serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    p.pool,
		MinVersion:   tls.VersionTLS12,
	}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0) // the rejected handshake is expected
	srv.StartTLS()
	t.Cleanup(srv.Close)

	trusting := func() *http.Client {
		return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: p.pool, MinVersion: tls.VersionTLS12}}}
	}

	t.Run("client certificate is presented", func(t *testing.T) {
		base := trusting()
		c, err := New(Config{BaseURL: srv.URL, CertPEM: p.clientCertPEM, KeyPEM: p.clientKeyPEM, HTTPClient: base, Logger: quietLogger()})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		accounts, err := c.Accounts(context.Background(), testToken)
		if err != nil {
			t.Fatalf("Accounts: %v", err)
		}
		if len(accounts) != 1 || accounts[0].ID != "acc_1" {
			t.Fatalf("accounts = %+v", accounts)
		}
		if got := base.Transport.(*http.Transport).TLSClientConfig.Certificates; len(got) != 0 {
			t.Fatalf("New modified the caller's transport: %d certificates", len(got))
		}
	})

	t.Run("certificate on the default transport", func(t *testing.T) {
		c, err := New(Config{BaseURL: srv.URL, CertPEM: p.clientCertPEM, KeyPEM: p.clientKeyPEM, Logger: quietLogger()})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		tlsConfig := c.http.Transport.(*http.Transport).TLSClientConfig
		if len(tlsConfig.Certificates) != 1 {
			t.Fatalf("certificates = %d, want 1", len(tlsConfig.Certificates))
		}
		tlsConfig.RootCAs = p.pool // trust the throwaway CA
		if _, err := c.Accounts(context.Background(), testToken); err != nil {
			t.Fatalf("Accounts: %v", err)
		}
	})

	t.Run("client without certificate is rejected", func(t *testing.T) {
		c, err := New(Config{BaseURL: srv.URL, HTTPClient: trusting(), Logger: quietLogger(), Sleep: (&recordingSleeper{}).sleep})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		_, err = c.Accounts(context.Background(), testToken)
		if err == nil {
			t.Fatal("Accounts without a client certificate succeeded")
		}
		var apiErr *APIError
		if errors.As(err, &apiErr) {
			t.Fatalf("request reached the handler (%v); want the TLS handshake to reject it", err)
		}
	})
}

func TestNewConfigErrors(t *testing.T) {
	p := newPKI(t)
	tests := []struct {
		name string
		cfg  Config
	}{
		{"certificate without key", Config{CertPEM: p.clientCertPEM}},
		{"key without certificate", Config{KeyPEM: p.clientKeyPEM}},
		{"malformed certificate", Config{CertPEM: []byte("not pem"), KeyPEM: p.clientKeyPEM}},
		{"transport that cannot carry a certificate", Config{
			CertPEM: p.clientCertPEM, KeyPEM: p.clientKeyPEM,
			HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, nil })},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := New(tt.cfg); err == nil {
				t.Fatal("New succeeded, want an error")
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestBasicAuthHeader(t *testing.T) {
	var gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("Authorization")
		user, pass, ok := r.BasicAuth()
		if !ok || user != testToken || pass != "" {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"account_id":"acc_1","ledger":"10.00","available":null}`)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL, nil)
	bal, err := c.Balance(context.Background(), testToken, "acc_1")
	if err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte(testToken+":")); gotHeader != want {
		t.Fatalf("Authorization = %q, want %q", gotHeader, want)
	}
	if bal.Ledger == nil || *bal.Ledger != "10.00" || bal.Available != nil {
		t.Fatalf("balance = %+v", bal)
	}
}

func TestEndpointsAndMethods(t *testing.T) {
	type call struct{ method, path string }
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, call{r.Method, r.URL.EscapedPath()})
		switch {
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/balances"):
			fmt.Fprint(w, `{"account_id":"a/b","ledger":"1.00"}`)
		default:
			fmt.Fprint(w, `[]`)
		}
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, nil)
	ctx := context.Background()

	if _, err := c.Accounts(ctx, testToken); err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	if _, err := c.Balance(ctx, testToken, "a/b"); err != nil {
		t.Fatalf("Balance: %v", err)
	}
	if err := c.DeleteEnrollment(ctx, testToken); err != nil {
		t.Fatalf("DeleteEnrollment: %v", err)
	}
	want := []call{
		{http.MethodGet, "/accounts"},
		{http.MethodGet, "/accounts/a%2Fb/balances"},
		{http.MethodDelete, "/accounts"},
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
	if _, err := c.Accounts(ctx, ""); err == nil {
		t.Fatal("Accounts with an empty token succeeded")
	}
}

// fakeLedger serves a fixed, newest-first transaction list with Teller's
// count/from_id/start_date/end_date semantics, recording each query.
type fakeLedger struct {
	rows        []bankfeed.TellerTransaction
	serverCap   int // when set, pages never exceed this many rows
	ignoreRange bool
	mu          sync.Mutex
	queries     []string
}

func (f *fakeLedger) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f.mu.Lock()
	f.queries = append(f.queries, r.URL.RawQuery)
	f.mu.Unlock()

	count, _ := strconv.Atoi(q.Get("count"))
	if f.serverCap > 0 {
		count = min(count, f.serverCap)
	}
	start := 0
	if from := q.Get("from_id"); from != "" {
		for i, row := range f.rows {
			if row.ID == from {
				start = i + 1
			}
		}
	}
	var page []bankfeed.TellerTransaction
	for _, row := range f.rows[start:] {
		if !f.ignoreRange {
			if s := q.Get("start_date"); s != "" && row.Date < s {
				continue
			}
			if e := q.Get("end_date"); e != "" && row.Date > e {
				continue
			}
		}
		page = append(page, row)
		if len(page) == count {
			break
		}
	}
	if page == nil {
		page = []bankfeed.TellerTransaction{}
	}
	_ = json.NewEncoder(w).Encode(page)
}

// rowsFrom builds newest-first rows, one per day ending on last.
func rowsFrom(last time.Time, n int) []bankfeed.TellerTransaction {
	rows := make([]bankfeed.TellerTransaction, n)
	for i := range rows {
		rows[i] = bankfeed.TellerTransaction{
			ID:     fmt.Sprintf("txn_%02d", i),
			Amount: "-1.00",
			Date:   last.AddDate(0, 0, -i).Format(time.DateOnly),
			Status: "posted",
		}
	}
	return rows
}

func ids(rows []bankfeed.TellerTransaction) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func TestTransactionsPagination(t *testing.T) {
	last := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name        string
		rows        int
		serverCap   int
		ignoreRange bool
		query       TxnQuery
		wantIDs     int
		wantFirst   string
		wantLast    string
		wantCalls   int
	}{
		{"all history across pages", 7, 0, false, TxnQuery{Count: 3}, 7, "txn_00", "txn_06", 4},
		{"exact multiple of page size ends on an empty page", 6, 0, false, TxnQuery{Count: 3}, 6, "txn_00", "txn_05", 3},
		{"server returning fewer rows than asked still yields everything", 7, 2, false, TxnQuery{Count: 5}, 7, "txn_00", "txn_06", 5},
		{"date range sent and honoured", 10, 0, false, TxnQuery{
			StartDate: last.AddDate(0, 0, -5), EndDate: last.AddDate(0, 0, -1), Count: 2,
		}, 5, "txn_01", "txn_05", 4},
		{"server ignoring the range is filtered and stops past the start", 30, 0, true, TxnQuery{
			StartDate: last.AddDate(0, 0, -4), EndDate: last.AddDate(0, 0, -2), Count: 3,
		}, 3, "txn_02", "txn_04", 2},
		{"default page size", 3, 0, false, TxnQuery{}, 3, "txn_00", "txn_02", 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &fakeLedger{rows: rowsFrom(last, tt.rows), serverCap: tt.serverCap, ignoreRange: tt.ignoreRange}
			srv := httptest.NewServer(fake)
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv.URL, nil)

			got, err := c.Transactions(context.Background(), testToken, "acc_1", tt.query)
			if err != nil {
				t.Fatalf("Transactions: %v", err)
			}
			if len(got) != tt.wantIDs || got[0].ID != tt.wantFirst || got[len(got)-1].ID != tt.wantLast {
				t.Fatalf("ids = %v, want %d from %s to %s", ids(got), tt.wantIDs, tt.wantFirst, tt.wantLast)
			}
			if len(fake.queries) != tt.wantCalls {
				t.Fatalf("calls = %d (%v), want %d", len(fake.queries), fake.queries, tt.wantCalls)
			}
			if !tt.query.StartDate.IsZero() && !strings.Contains(fake.queries[0], "start_date="+tt.query.StartDate.Format(time.DateOnly)) {
				t.Fatalf("first query %q lacks start_date", fake.queries[0])
			}
			if !tt.query.EndDate.IsZero() && !strings.Contains(fake.queries[0], "end_date="+tt.query.EndDate.Format(time.DateOnly)) {
				t.Fatalf("first query %q lacks end_date", fake.queries[0])
			}
			if len(fake.queries) > 1 && !strings.Contains(fake.queries[1], "from_id=") {
				t.Fatalf("second query %q lacks from_id", fake.queries[1])
			}
		})
	}
}

func TestTransactionsStalledPagination(t *testing.T) {
	page := rowsFrom(time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), 2)
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(page) // ignores from_id: same page forever
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, nil)

	got, err := c.Transactions(context.Background(), testToken, "acc_1", TxnQuery{Count: 2})
	if !errors.Is(err, ErrPaginationStalled) {
		t.Fatalf("err = %v, want ErrPaginationStalled", err)
	}
	if got != nil || calls != 2 {
		t.Fatalf("got %v after %d calls, want no rows after 2 calls", ids(got), calls)
	}
}

func TestTransactionsPageCap(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		fmt.Fprintf(w, `[{"id":"txn_%d","date":"2026-12-10","amount":"-1.00"}]`, calls)
	}))
	t.Cleanup(srv.Close)
	c := newTestClient(t, srv.URL, nil)

	got, err := c.Transactions(context.Background(), testToken, "acc_1", TxnQuery{Count: 1})
	if !errors.Is(err, ErrTooManyPages) {
		t.Fatalf("err = %v, want ErrTooManyPages", err)
	}
	if got != nil {
		t.Fatalf("got %d rows with the error, want none", len(got))
	}
	if calls != maxPages {
		t.Fatalf("calls = %d, want %d", calls, maxPages)
	}
}

// scripted answers each request with the next response in turn.
type scripted struct {
	mu        sync.Mutex
	responses []response
	calls     int
}

type response struct {
	status int
	body   string
	header map[string]string
}

func (s *scripted) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	r := s.responses[min(s.calls, len(s.responses)-1)]
	s.calls++
	s.mu.Unlock()
	for k, v := range r.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(r.status)
	_, _ = io.WriteString(w, r.body)
}

func tellerError(code, message string) string {
	return fmt.Sprintf(`{"error":{"code":%q,"message":%q}}`, code, message)
}

func TestErrorMappingAndRetry(t *testing.T) {
	ok := response{status: http.StatusOK, body: `[]`}
	tests := []struct {
		name         string
		responses    []response
		wantErr      bool
		wantStatus   int
		wantCode     string
		disconnected bool
		closed       bool
		rateLimited  bool
		wantCalls    int
		wantWaits    []time.Duration
	}{
		{
			name:      "disconnected enrollment",
			responses: []response{{status: 404, body: tellerError("enrollment.disconnected.user_action.mfa_required", "MFA needed")}},
			wantErr:   true, wantStatus: 404, wantCode: "enrollment.disconnected.user_action.mfa_required",
			disconnected: true, wantCalls: 1,
		},
		{
			name:      "plain not found is not a disconnection",
			responses: []response{{status: 404, body: tellerError("not_found", "no such account")}},
			wantErr:   true, wantStatus: 404, wantCode: "not_found", wantCalls: 1,
		},
		{
			name:      "closed account",
			responses: []response{{status: 410, body: tellerError("account.closed", "closed")}},
			wantErr:   true, wantStatus: 410, wantCode: "account.closed", closed: true, wantCalls: 1,
		},
		{
			name:      "rate limited twice gives up as rate limited",
			responses: []response{{status: 429, body: tellerError("rate_limited", "slow down"), header: map[string]string{"Retry-After": "7"}}},
			wantErr:   true, wantStatus: 429, wantCode: "rate_limited", rateLimited: true,
			wantCalls: 2, wantWaits: []time.Duration{7 * time.Second},
		},
		{
			name:      "rate limited then succeeds",
			responses: []response{{status: 429, body: tellerError("rate_limited", "slow down")}, ok},
			wantCalls: 2, wantWaits: []time.Duration{rateLimitBackoff},
		},
		{
			name:      "Retry-After is capped",
			responses: []response{{status: 429, header: map[string]string{"Retry-After": "3600"}}, ok},
			wantCalls: 2, wantWaits: []time.Duration{maxBackoff},
		},
		{
			name:      "server error then succeeds",
			responses: []response{{status: 503, body: tellerError("unavailable", "try later")}, ok},
			wantCalls: 2, wantWaits: []time.Duration{retryBackoff},
		},
		{
			name:      "non-JSON server error keeps its status",
			responses: []response{{status: 502, body: "<html>bad gateway</html>"}},
			wantErr:   true, wantStatus: 502, wantCalls: 2, wantWaits: []time.Duration{retryBackoff},
		},
		{
			name:      "client error is not retried",
			responses: []response{{status: 400, body: tellerError("bad_request", "nope")}},
			wantErr:   true, wantStatus: 400, wantCode: "bad_request", wantCalls: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &scripted{responses: tt.responses}
			srv := httptest.NewServer(s)
			t.Cleanup(srv.Close)
			sleeper := &recordingSleeper{}
			c := newTestClient(t, srv.URL, sleeper)

			_, err := c.Accounts(context.Background(), testToken)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if s.calls != tt.wantCalls {
				t.Fatalf("calls = %d, want %d", s.calls, tt.wantCalls)
			}
			if fmt.Sprint(sleeper.waits) != fmt.Sprint(tt.wantWaits) {
				t.Fatalf("waits = %v, want %v", sleeper.waits, tt.wantWaits)
			}
			if !tt.wantErr {
				return
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("err %v is not an *APIError", err)
			}
			if apiErr.Status != tt.wantStatus || apiErr.Code != tt.wantCode {
				t.Fatalf("APIError = %+v, want status %d code %q", apiErr, tt.wantStatus, tt.wantCode)
			}
			if IsDisconnected(err) != tt.disconnected || IsAccountClosed(err) != tt.closed || IsRateLimited(err) != tt.rateLimited {
				t.Fatalf("helpers: disconnected=%v closed=%v rateLimited=%v", IsDisconnected(err), IsAccountClosed(err), IsRateLimited(err))
			}
			if strings.Contains(err.Error(), testToken) {
				t.Fatalf("error leaks the token: %v", err)
			}
		})
	}
}

func TestTimeoutIsRetriedOnce(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		if n == 1 {
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		fmt.Fprint(w, `[]`)
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	sleeper := &recordingSleeper{}
	c, err := New(Config{BaseURL: srv.URL, Timeout: 100 * time.Millisecond, Sleep: sleeper.sleep, Logger: quietLogger()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Accounts(context.Background(), testToken); err != nil {
		t.Fatalf("Accounts: %v", err)
	}
	if calls != 2 || len(sleeper.waits) != 1 {
		t.Fatalf("calls = %d waits = %v, want 2 calls and 1 wait", calls, sleeper.waits)
	}
}

func TestCancelledContextStopsRetry(t *testing.T) {
	s := &scripted{responses: []response{{status: 503}}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	c, err := New(Config{BaseURL: srv.URL, Logger: quietLogger(), Sleep: func(context.Context, time.Duration) error {
		cancel()
		return context.Canceled
	}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := c.Accounts(ctx, testToken); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if s.calls != 1 {
		t.Fatalf("calls = %d, want 1", s.calls)
	}
}

func TestTransportErrorDoesNotLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // nothing listens any more
	c := newTestClient(t, url, &recordingSleeper{})
	_, err := c.Transactions(context.Background(), testToken, "acc_1", TxnQuery{})
	if err == nil {
		t.Fatal("Transactions against a closed server succeeded")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("error leaks the token: %v", err)
	}
}
