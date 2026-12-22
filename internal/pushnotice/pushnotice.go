// SPDX-License-Identifier: MIT

// Package pushnotice writes the push notifications the server sends about a
// household's bank connections, and encodes them the way the app's service
// worker reads them.
//
// A notice names the bank and says how many transactions arrived. It never
// carries an amount, a merchant or an account name: the text is shown on a
// lock screen, and the household chose that nothing sensitive appears there.
package pushnotice

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Notice is one notification as the service worker shows it.
type Notice struct {
	// Title and Body are the two lines of the notification.
	Title string `json:"title"`
	Body  string `json:"body"`
	// URL is the page of the app a tap opens.
	URL string `json:"url"`
	// Tag, when set, makes a newer notice with the same tag replace this one
	// instead of stacking beside it.
	Tag string `json:"tag,omitempty"`
}

// fallbackBank names a bank whose name the server does not have.
const fallbackBank = "Your bank"

// NewTransactions says that count new transactions arrived from the bank
// named institution. It has no tag, so two syncs show two notices and neither
// count is lost.
func NewTransactions(institution string, count int) Notice {
	body := strconv.Itoa(count) + " new transactions"
	if count == 1 {
		body = "1 new transaction"
	}
	return Notice{Title: bankName(institution), Body: body, URL: "/transactions"}
}

// SignInNeeded says that the bank named institution stopped sending
// transactions until someone signs in to it again. Repeats replace each other.
func SignInNeeded(institution string) Notice {
	name := bankName(institution)
	return Notice{Title: name, Body: "Sign in to this bank again to keep it up to date.", URL: "/accounts",
		Tag: "bank-signin-" + strings.ToLower(strings.Join(strings.Fields(name), "-"))}
}

// Test is the notice a person asks for to check that notifications reach a
// device.
func Test() Notice {
	return Notice{Title: "CashFlux", Body: "Notifications are working on this device.", URL: "/", Tag: "push-test"}
}

func bankName(institution string) string {
	if name := strings.TrimSpace(institution); name != "" {
		return name
	}
	return fallbackBank
}

// Payload encodes n for the push message body.
func (n Notice) Payload() ([]byte, error) {
	b, err := json.Marshal(n)
	if err != nil {
		return nil, fmt.Errorf("pushnotice: encode: %w", err)
	}
	return b, nil
}
