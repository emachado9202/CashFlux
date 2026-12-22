// SPDX-License-Identifier: MIT

package pushnotice

import (
	"encoding/json"
	"testing"
)

func TestNewTransactions(t *testing.T) {
	tests := []struct {
		institution string
		count       int
		title, body string
	}{
		{"Chase", 3, "Chase", "3 new transactions"},
		{"Chase", 1, "Chase", "1 new transaction"},
		{"  Bank of America ", 12, "Bank of America", "12 new transactions"},
		{"", 2, "Your bank", "2 new transactions"},
	}
	for _, tt := range tests {
		got := NewTransactions(tt.institution, tt.count)
		if got.Title != tt.title || got.Body != tt.body || got.URL != "/transactions" || got.Tag != "" {
			t.Errorf("NewTransactions(%q, %d) = %+v", tt.institution, tt.count, got)
		}
	}
}

func TestSignInNeeded(t *testing.T) {
	got := SignInNeeded("Bank of America")
	if got.Title != "Bank of America" || got.Body != "Sign in to this bank again to keep it up to date." || got.URL != "/accounts" {
		t.Fatalf("SignInNeeded = %+v", got)
	}
	if got.Tag != "bank-signin-bank-of-america" || SignInNeeded("bank of  america").Tag != got.Tag {
		t.Fatalf("tag = %q; the same bank must replace its own earlier notice", got.Tag)
	}
	if SignInNeeded("Chase").Tag == got.Tag {
		t.Fatal("two banks share a tag, so one notice would hide the other")
	}
	if SignInNeeded("").Title != "Your bank" {
		t.Fatal("a bank with no name has no title")
	}
}

func TestPayloadIsWhatTheServiceWorkerReads(t *testing.T) {
	b, err := NewTransactions("Chase", 3).Payload()
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"title":"Chase","body":"3 new transactions","url":"/transactions"}`; string(b) != want {
		t.Fatalf("payload = %s, want %s", b, want)
	}
	var back Notice
	if err := json.Unmarshal(b, &back); err != nil || back != NewTransactions("Chase", 3) {
		t.Fatalf("round trip = %+v, %v", back, err)
	}
	if b, _ := Test().Payload(); len(b) == 0 {
		t.Fatal("test notice has no payload")
	}
}
