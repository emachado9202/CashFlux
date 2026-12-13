// SPDX-License-Identifier: MIT

package teller

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"
)

func sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyWebhook(t *testing.T) {
	const secret = "whsec_current"
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	ts := now.Add(-30 * time.Second).Unix()
	body := []byte(`{"id":"wh_1","type":"webhook.test","payload":{},"timestamp":"2026-12-13T12:00:00Z"}`)
	good := sign(secret, ts, body)
	t1 := "t=" + strconv.FormatInt(ts, 10)

	tests := []struct {
		name    string
		secret  string
		header  string
		body    []byte
		wantErr error
	}{
		{"valid", secret, t1 + ",v1=" + good, body, nil},
		{"valid with spaces", secret, " " + t1 + " , v1=" + good + " ", body, nil},
		{"rotated secret, second v1 matches", secret, t1 + ",v1=" + sign("whsec_old", ts, body) + ",v1=" + good, body, nil},
		{"rotated secret, first v1 matches", "whsec_old", t1 + ",v1=" + sign("whsec_old", ts, body) + ",v1=" + good, body, nil},
		{"tampered body", secret, t1 + ",v1=" + good, append([]byte(nil), append(body, ' ')...), ErrWebhookSignature},
		{"wrong secret", "whsec_other", t1 + ",v1=" + good, body, ErrWebhookSignature},
		{"signature not hex", secret, t1 + ",v1=zzzz", body, ErrWebhookSignature},
		{"stale timestamp", secret, "t=" + strconv.FormatInt(now.Add(-4*time.Minute).Unix(), 10) + ",v1=" + sign(secret, now.Add(-4*time.Minute).Unix(), body), body, ErrWebhookStale},
		{"future timestamp", secret, "t=" + strconv.FormatInt(now.Add(4*time.Minute).Unix(), 10) + ",v1=" + sign(secret, now.Add(4*time.Minute).Unix(), body), body, ErrWebhookStale},
		{"timestamp from another delivery", secret, "t=" + strconv.FormatInt(ts+1, 10) + ",v1=" + good, body, ErrWebhookSignature},
		{"missing timestamp", secret, "v1=" + good, body, errAny},
		{"missing v1", secret, t1, body, errAny},
		{"non-numeric timestamp", secret, "t=abc,v1=" + good, body, errAny},
		{"empty secret", "", t1 + ",v1=" + good, body, errAny},
		{"empty header", secret, "", body, errAny},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := VerifyWebhook(tt.secret, tt.header, tt.body, now)
			switch {
			case tt.wantErr == nil && err != nil:
				t.Fatalf("err = %v, want success", err)
			case tt.wantErr == errAny && err == nil:
				t.Fatal("succeeded, want an error")
			case tt.wantErr != nil && tt.wantErr != errAny && !errors.Is(err, tt.wantErr):
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestParseWebhook(t *testing.T) {
	t.Run("enrollment disconnected", func(t *testing.T) {
		w, err := ParseWebhook([]byte(`{"id":"wh_1","type":"enrollment.disconnected","timestamp":"2026-12-13T12:00:00Z",
			"payload":{"enrollment_id":"enr_1","reason":"disconnected.user_action.mfa_required"}}`))
		if err != nil {
			t.Fatalf("ParseWebhook: %v", err)
		}
		p, err := w.EnrollmentDisconnected()
		if err != nil {
			t.Fatalf("EnrollmentDisconnected: %v", err)
		}
		if p.EnrollmentID != "enr_1" || p.Reason != "disconnected.user_action.mfa_required" {
			t.Fatalf("payload = %+v", p)
		}
		if when, err := w.Time(); err != nil || !when.Equal(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)) {
			t.Fatalf("Time = %v, %v", when, err)
		}
		if _, err := w.TransactionsProcessed(); !errors.Is(err, ErrWebhookType) {
			t.Fatalf("TransactionsProcessed on another type: err = %v", err)
		}
	})

	t.Run("transactions processed", func(t *testing.T) {
		w, err := ParseWebhook([]byte(`{"id":"wh_2","type":"transactions.processed","timestamp":"2026-12-13T12:00:00Z",
			"payload":{"transactions":[{"id":"txn_1","account_id":"acc_1","amount":"-4.50","date":"2026-12-12","status":"posted",
			"details":{"category":"dining","counterparty":{"name":"CAFE","type":"organization"}}}]}}`))
		if err != nil {
			t.Fatalf("ParseWebhook: %v", err)
		}
		p, err := w.TransactionsProcessed()
		if err != nil {
			t.Fatalf("TransactionsProcessed: %v", err)
		}
		if len(p.Transactions) != 1 || p.Transactions[0].ID != "txn_1" || p.Transactions[0].Details.Counterparty.Name != "CAFE" {
			t.Fatalf("payload = %+v", p)
		}
	})

	t.Run("number verification processed", func(t *testing.T) {
		w, err := ParseWebhook([]byte(`{"id":"wh_3","type":"account.number_verification.processed","timestamp":"x",
			"payload":{"account_id":"acc_1","status":"completed"}}`))
		if err != nil {
			t.Fatalf("ParseWebhook: %v", err)
		}
		p, err := w.NumberVerificationProcessed()
		if err != nil || p.AccountID != "acc_1" || p.Status != "completed" {
			t.Fatalf("payload = %+v, err = %v", p, err)
		}
		if _, err := w.Time(); err == nil {
			t.Fatal("Time parsed a malformed timestamp")
		}
	})

	t.Run("test event and unknown types decode", func(t *testing.T) {
		for _, kind := range []string{EventWebhookTest, "something.new"} {
			w, err := ParseWebhook([]byte(`{"id":"wh_4","type":"` + kind + `","payload":{}}`))
			if err != nil || w.Type != kind {
				t.Fatalf("ParseWebhook(%s) = %+v, %v", kind, w, err)
			}
		}
	})

	t.Run("missing payload", func(t *testing.T) {
		w, err := ParseWebhook([]byte(`{"id":"wh_5","type":"enrollment.disconnected"}`))
		if err != nil {
			t.Fatalf("ParseWebhook: %v", err)
		}
		if _, err := w.EnrollmentDisconnected(); err == nil {
			t.Fatal("EnrollmentDisconnected with no payload succeeded")
		}
	})

	t.Run("malformed JSON", func(t *testing.T) {
		if _, err := ParseWebhook([]byte(`{`)); err == nil {
			t.Fatal("ParseWebhook accepted malformed JSON")
		}
	})
}
