// SPDX-License-Identifier: MIT

package plaid

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type webhookKit struct {
	t       *testing.T
	priv    *ecdsa.PrivateKey
	jwk     JWK
	fetches int
	now     time.Time
}

func newWebhookKit(t *testing.T) *webhookKit {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pt, err := priv.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding
	return &webhookKit{t: t, priv: priv, now: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		jwk: JWK{Alg: "ES256", Crv: "P-256", Kid: "kid_1", Kty: "EC", Use: "sig", X: enc.EncodeToString(pt[1:33]), Y: enc.EncodeToString(pt[33:])}}
}

func (k *webhookKit) fetch(_ context.Context, kid string) (JWK, error) {
	k.fetches++
	if kid != k.jwk.Kid {
		return JWK{}, errors.New("unknown key")
	}
	return k.jwk, nil
}

// token signs claims for body with the kit's key under header fields.
func (k *webhookKit) token(alg, kid string, iat time.Time, body []byte) string {
	k.t.Helper()
	enc := base64.RawURLEncoding
	h, _ := json.Marshal(map[string]string{"alg": alg, "kid": kid, "typ": "JWT"})
	sum := sha256.Sum256(body)
	c, _ := json.Marshal(map[string]any{"iat": iat.Unix(), "request_body_sha256": hex.EncodeToString(sum[:])})
	input := enc.EncodeToString(h) + "." + enc.EncodeToString(c)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, k.priv, digest[:])
	if err != nil {
		k.t.Fatal(err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + enc.EncodeToString(sig)
}

func TestVerifierAcceptsAGenuineWebhook(t *testing.T) {
	k := newWebhookKit(t)
	v := NewVerifier(k.fetch)
	body := []byte(`{"webhook_type":"TRANSACTIONS","webhook_code":"SYNC_UPDATES_AVAILABLE","item_id":"item_1","historical_update_complete":true}`)
	if err := v.Verify(context.Background(), k.token("ES256", "kid_1", k.now.Add(-time.Minute), body), body, k.now); err != nil {
		t.Fatal(err)
	}
	// The key is cached by id.
	if err := v.Verify(context.Background(), k.token("ES256", "kid_1", k.now, body), body, k.now); err != nil || k.fetches != 1 {
		t.Fatalf("second webhook: err=%v fetches=%d", err, k.fetches)
	}
	w, err := ParseWebhook(body)
	if err != nil || w.Type != WebhookTypeTransactions || w.Code != WebhookSyncUpdatesAvailable || w.ItemID != "item_1" || !w.HistoricalUpdateComplete {
		t.Fatalf("webhook = %+v, %v", w, err)
	}
	w, _ = ParseWebhook([]byte(`{"webhook_type":"ITEM","webhook_code":"ERROR","item_id":"item_1","error":{"error_code":"ITEM_LOGIN_REQUIRED"}}`))
	if w.ErrorCode() != CodeItemLoginRequired {
		t.Fatalf("error code = %q", w.ErrorCode())
	}
}

func TestVerifierRejects(t *testing.T) {
	body := []byte(`{"webhook_type":"ITEM"}`)
	cases := []struct {
		name      string
		header    func(k *webhookKit) string
		body      []byte
		mutate    func(k *webhookKit)
		wantFetch bool
	}{
		{name: "malformed", header: func(*webhookKit) string { return "a.b" }},
		{name: "wrong algorithm, checked before any fetch", header: func(k *webhookKit) string { return k.token("HS256", "kid_1", k.now, body) }},
		{name: "no algorithm", header: func(k *webhookKit) string { return k.token("none", "kid_1", k.now, body) }},
		{name: "older than five minutes", header: func(k *webhookKit) string { return k.token("ES256", "kid_1", k.now.Add(-6*time.Minute), body) }, wantFetch: true},
		{name: "issued in the future", header: func(k *webhookKit) string { return k.token("ES256", "kid_1", k.now.Add(10*time.Minute), body) }, wantFetch: true},
		{name: "body changed", header: func(k *webhookKit) string { return k.token("ES256", "kid_1", k.now, body) }, body: []byte(`{"webhook_type":"ITEM" }`), wantFetch: true},
		{name: "signature tampered", header: func(k *webhookKit) string {
			tok := k.token("ES256", "kid_1", k.now, body)
			b := []byte(tok)
			if b[len(b)-2] == 'A' {
				b[len(b)-2] = 'B'
			} else {
				b[len(b)-2] = 'A'
			}
			return string(b)
		}, wantFetch: true},
		{name: "unknown key", header: func(k *webhookKit) string { return k.token("ES256", "kid_other", k.now, body) }, wantFetch: true},
		{name: "expired key", header: func(k *webhookKit) string { return k.token("ES256", "kid_1", k.now, body) }, wantFetch: true,
			mutate: func(k *webhookKit) { at := k.now.Unix(); k.jwk.ExpiredAt = &at }},
		{name: "not a P-256 key", header: func(k *webhookKit) string { return k.token("ES256", "kid_1", k.now, body) }, wantFetch: true,
			mutate: func(k *webhookKit) { k.jwk.Crv = "P-384" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := newWebhookKit(t)
			if tc.mutate != nil {
				tc.mutate(k)
			}
			got := tc.body
			if got == nil {
				got = body
			}
			err := NewVerifier(k.fetch).Verify(context.Background(), tc.header(k), got, k.now)
			if !errors.Is(err, ErrWebhookRejected) {
				t.Fatalf("err = %v, want rejected", err)
			}
			if (k.fetches > 0) != tc.wantFetch {
				t.Fatalf("fetches = %d, want fetch %v", k.fetches, tc.wantFetch)
			}
		})
	}
}

func TestVerifierRemembersUnknownKeysBriefly(t *testing.T) {
	k := newWebhookKit(t)
	v := NewVerifier(k.fetch)
	body := []byte(`{}`)
	for i := 0; i < 3; i++ {
		_ = v.Verify(context.Background(), k.token("ES256", "kid_other", k.now, body), body, k.now)
	}
	if k.fetches != 1 {
		t.Fatalf("an unknown key was fetched %d times within a minute", k.fetches)
	}
	later := k.now.Add(2 * keyMissTTL)
	_ = v.Verify(context.Background(), k.token("ES256", "kid_other", later, body), body, later)
	if k.fetches != 2 {
		t.Fatalf("fetches after the miss expired = %d", k.fetches)
	}
}
