// SPDX-License-Identifier: MIT

package plaid

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testClientID = "client_abc"
	testSecret   = "secret_xyz"
	testToken    = "access-sandbox-secret-token"
)

// fakePlaid answers Plaid endpoints from handlers keyed by path and records
// every request body.
type fakePlaid struct {
	t        *testing.T
	mu       sync.Mutex
	handlers map[string]func(body map[string]any) (int, any)
	calls    []fakeCall
}

type fakeCall struct {
	path string
	body map[string]any
}

func newFakePlaid(t *testing.T) (*fakePlaid, *Client) {
	t.Helper()
	f := &fakePlaid{t: t, handlers: map[string]func(map[string]any) (int, any){}}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c, err := New(Config{BaseURL: srv.URL, ClientID: testClientID, Secret: testSecret,
		Sleep: func(context.Context, time.Duration) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	return f, c
}

func (f *fakePlaid) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		f.t.Errorf("%s %s with content type %q", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
	}
	if r.Header.Get("PLAID-CLIENT-ID") != testClientID || r.Header.Get("PLAID-SECRET") != testSecret {
		f.t.Errorf("%s: credentials not in headers", r.URL.Path)
	}
	raw, _ := io.ReadAll(r.Body)
	if strings.Contains(string(raw), testSecret) {
		f.t.Errorf("%s: the secret is in the body", r.URL.Path)
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{path: r.URL.Path, body: body})
	h := f.handlers[r.URL.Path]
	f.mu.Unlock()
	if h == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	status, out := h(body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(out)
}

func (f *fakePlaid) handle(path string, h func(map[string]any) (int, any)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[path] = h
}

func (f *fakePlaid) callsTo(path string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.path == path {
			out = append(out, c)
		}
	}
	return out
}

func plaidError(code string) map[string]any {
	return map[string]any{"error_type": "ITEM_ERROR", "error_code": code, "error_message": "msg",
		"display_message": "the bank said: " + testToken, "request_id": "req_1"}
}

func TestNewValidatesConfig(t *testing.T) {
	for _, cfg := range []Config{
		{ClientID: "a", Secret: "b"},
		{BaseURL: "not a url", ClientID: "a", Secret: "b"},
		{BaseURL: SandboxURL, Secret: "b"},
		{BaseURL: SandboxURL, ClientID: "a"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("New(%+v) succeeded", cfg)
		}
	}
	if BaseURL(EnvSandbox) != SandboxURL || BaseURL(EnvProduction) != ProductionURL || BaseURL("development") != "" {
		t.Fatal("BaseURL maps environments wrongly")
	}
}

func TestCreateLinkToken(t *testing.T) {
	f, c := newFakePlaid(t)
	f.handle("/link/token/create", func(map[string]any) (int, any) {
		return 200, map[string]any{"link_token": "link-sandbox-1", "expiration": "2026-12-13T16:00:00Z"}
	})
	tok, err := c.CreateLinkToken(context.Background(), LinkTokenRequest{ClientName: strings.Repeat("C", 40), ClientUserID: "ws_opaque",
		WebhookURL: "https://example.test/hook", DaysRequested: 730})
	if err != nil || tok.Token != "link-sandbox-1" || !tok.Expiration.Equal(time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC)) {
		t.Fatalf("CreateLinkToken = %+v, %v", tok, err)
	}
	body := f.callsTo("/link/token/create")[0].body
	if len(body["client_name"].(string)) != 30 || body["language"] != "en" || body["webhook"] != "https://example.test/hook" {
		t.Fatalf("body = %v", body)
	}
	if user := body["user"].(map[string]any); user["client_user_id"] != "ws_opaque" {
		t.Fatalf("user = %v", user)
	}
	if p := body["products"].([]any); len(p) != 1 || p[0] != "transactions" {
		t.Fatalf("products = %v", p)
	}
	if tx := body["transactions"].(map[string]any); tx["days_requested"] != float64(730) {
		t.Fatalf("transactions = %v", tx)
	}
	if _, ok := body["access_token"]; ok {
		t.Fatal("a new link sent an access token")
	}

	// Update mode repairs an Item: its access token, and no products.
	if _, err := c.CreateLinkToken(context.Background(), LinkTokenRequest{ClientName: "CashFlux", ClientUserID: "ws_opaque", AccessToken: testToken, DaysRequested: 730}); err != nil {
		t.Fatal(err)
	}
	body = f.callsTo("/link/token/create")[1].body
	if body["access_token"] != testToken || body["products"] != nil || body["transactions"] != nil {
		t.Fatalf("update-mode body = %v", body)
	}
	if _, err := c.CreateLinkToken(context.Background(), LinkTokenRequest{ClientName: "CashFlux"}); err == nil {
		t.Fatal("a link token without a client user id was asked for")
	}
}

func TestExchangeAccountsRemove(t *testing.T) {
	f, c := newFakePlaid(t)
	f.handle("/item/public_token/exchange", func(b map[string]any) (int, any) {
		if b["public_token"] != "public-sandbox-1" {
			return 400, plaidError("INVALID_PUBLIC_TOKEN")
		}
		return 200, map[string]any{"access_token": testToken, "item_id": "item_1"}
	})
	f.handle("/accounts/get", func(b map[string]any) (int, any) {
		return 200, map[string]any{
			"item": map[string]any{"item_id": "item_1", "institution_id": "ins_3"},
			"accounts": []any{map[string]any{"account_id": "acc_1", "name": "Checking", "mask": "1234", "type": "depository", "subtype": "checking",
				"balances": map[string]any{"current": 110.25, "available": nil, "limit": nil, "iso_currency_code": "USD"}}},
		}
	})
	f.handle("/item/remove", func(map[string]any) (int, any) { return 200, map[string]any{"request_id": "r"} })

	ex, err := c.ExchangePublicToken(context.Background(), "public-sandbox-1")
	if err != nil || ex.AccessToken != testToken || ex.ItemID != "item_1" {
		t.Fatalf("Exchange = %+v, %v", ex, err)
	}
	if _, err := c.ExchangePublicToken(context.Background(), "public-other"); Code(err) != "INVALID_PUBLIC_TOKEN" {
		t.Fatalf("bad public token: %v", err)
	}
	resp, err := c.Accounts(context.Background(), testToken)
	if err != nil || len(resp.Accounts) != 1 || resp.Item.ItemID != "item_1" {
		t.Fatalf("Accounts = %+v, %v", resp, err)
	}
	a := resp.Accounts[0]
	if a.Mask != "1234" || a.Currency() != "USD" || a.Balances.Current == nil || a.Balances.Current.String() != "110.25" ||
		a.Balances.Available != nil || a.Balances.Limit != nil {
		t.Fatalf("account = %+v", a)
	}
	if got := f.callsTo("/accounts/get")[0].body["access_token"]; got != testToken {
		t.Fatalf("accounts sent token %v", got)
	}
	if err := c.RemoveItem(context.Background(), testToken); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveItem(context.Background(), ""); err == nil {
		t.Fatal("an empty access token was sent")
	}
}

func TestErrorsNeverCarrySecrets(t *testing.T) {
	f, c := newFakePlaid(t)
	f.handle("/accounts/get", func(map[string]any) (int, any) { return 400, plaidError(CodeItemLoginRequired) })
	_, err := c.Accounts(context.Background(), testToken)
	if !IsLoginRequired(err) {
		t.Fatalf("err = %v, want login required", err)
	}
	for _, secret := range []string{testToken, testSecret, "the bank said"} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error %q carries %q", err, secret)
		}
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Type != "ITEM_ERROR" || apiErr.RequestID != "req_1" {
		t.Fatalf("APIError = %+v", apiErr)
	}
	if len(f.callsTo("/accounts/get")) != 1 {
		t.Fatal("a 400 was retried")
	}
}

func TestRetriesOnceOnServerErrorAndRateLimit(t *testing.T) {
	f, c := newFakePlaid(t)
	n := 0
	f.handle("/item/remove", func(map[string]any) (int, any) {
		n++
		if n == 1 {
			return 500, map[string]any{"error_type": "API_ERROR", "error_code": "INTERNAL_SERVER_ERROR"}
		}
		return 200, map[string]any{}
	})
	if err := c.RemoveItem(context.Background(), testToken); err != nil || n != 2 {
		t.Fatalf("after a 500: err=%v calls=%d", err, n)
	}
	f.handle("/accounts/get", func(map[string]any) (int, any) { return 429, plaidError(CodeRateLimitExceeded) })
	_, err := c.Accounts(context.Background(), testToken)
	if !IsRateLimited(err) || len(f.callsTo("/accounts/get")) != 2 {
		t.Fatalf("rate limited: err=%v calls=%d", err, len(f.callsTo("/accounts/get")))
	}
	if retryAfter("7") != 7*time.Second || retryAfter("") != rateLimitBackoff || retryAfter("999") != maxBackoff {
		t.Fatal("retryAfter is wrong")
	}
}

func txn(id string) map[string]any {
	return map[string]any{"transaction_id": id, "account_id": "acc_1", "amount": 1.5, "date": "2026-12-10", "name": "X", "pending": false}
}

func page(added, modified []any, removed []string, next string, more bool) map[string]any {
	var rem []any
	for _, id := range removed {
		rem = append(rem, map[string]any{"transaction_id": id, "account_id": "acc_1"})
	}
	return map[string]any{"added": added, "modified": modified, "removed": rem, "next_cursor": next, "has_more": more,
		"accounts":                   []any{map[string]any{"account_id": "acc_1", "type": "depository", "balances": map[string]any{"current": 1}}},
		"transactions_update_status": "HISTORICAL_UPDATE_COMPLETE"}
}

func TestSyncPagesAndCollapses(t *testing.T) {
	f, c := newFakePlaid(t)
	pages := map[string]map[string]any{
		"":   page([]any{txn("a"), txn("b"), txn("c")}, nil, []string{"old1"}, "c1", true),
		"c1": page([]any{txn("d")}, []any{txn("b"), txn("old2")}, []string{"c", "old3"}, "c2", false),
	}
	f.handle("/transactions/sync", func(b map[string]any) (int, any) {
		cursor, _ := b["cursor"].(string)
		if b["count"] != float64(500) {
			t.Errorf("count = %v", b["count"])
		}
		return 200, pages[cursor]
	})
	res, err := c.Sync(context.Background(), testToken, "")
	if err != nil {
		t.Fatal(err)
	}
	ids := func(ts []string) string { return strings.Join(ts, ",") }
	var added, modified, removed []string
	for _, x := range res.Added {
		added = append(added, x.TransactionID)
	}
	for _, x := range res.Modified {
		modified = append(modified, x.TransactionID)
	}
	for _, x := range res.Removed {
		removed = append(removed, x.TransactionID)
	}
	if ids(added) != "a,b,d" || ids(modified) != "old2" || ids(removed) != "old1,old3" {
		t.Fatalf("added=%v modified=%v removed=%v", added, modified, removed)
	}
	if res.NextCursor != "c2" || res.UpdateStatus != "HISTORICAL_UPDATE_COMPLETE" || len(res.Accounts) != 1 || res.Changes() != 6 {
		t.Fatalf("result = %+v", res)
	}
	if _, ok := f.callsTo("/transactions/sync")[0].body["cursor"]; ok {
		t.Fatal("an empty cursor was sent instead of omitted")
	}
}

func TestSyncRestartsWhenDataChangesDuringPaging(t *testing.T) {
	f, c := newFakePlaid(t)
	mutated := false
	f.handle("/transactions/sync", func(b map[string]any) (int, any) {
		switch b["cursor"] {
		case "start":
			return 200, page([]any{txn("a")}, nil, nil, "mid", true)
		case "mid":
			if !mutated {
				mutated = true
				return 400, map[string]any{"error_type": "TRANSACTIONS_ERROR", "error_code": CodeMutationDuringPagination}
			}
			return 200, page([]any{txn("b")}, nil, nil, "end", false)
		}
		return 400, plaidError("INVALID_CURSOR")
	})
	res, err := c.Sync(context.Background(), testToken, "start")
	if err != nil || len(res.Added) != 2 || res.NextCursor != "end" {
		t.Fatalf("Sync = %+v, %v", res, err)
	}
	var cursors []any
	for _, call := range f.callsTo("/transactions/sync") {
		cursors = append(cursors, call.body["cursor"])
	}
	if len(cursors) != 4 || cursors[2] != "start" {
		t.Fatalf("cursors = %v, want the loop restarted from the first cursor", cursors)
	}

	f.handle("/transactions/sync", func(map[string]any) (int, any) {
		return 400, map[string]any{"error_code": CodeMutationDuringPagination}
	})
	if _, err := c.Sync(context.Background(), testToken, "start"); !errors.Is(err, ErrSyncUnstable) {
		t.Fatalf("endless mutation: %v", err)
	}
	f.handle("/transactions/sync", func(map[string]any) (int, any) { return 400, plaidError(CodeItemLoginRequired) })
	if _, err := c.Sync(context.Background(), testToken, "start"); !IsLoginRequired(err) {
		t.Fatalf("login required: %v", err)
	}
}
