// SPDX-License-Identifier: MIT

package teller

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/bankfeed"
)

// WebhookTolerance is how far a webhook's signed timestamp may be from the
// server's clock before it is rejected as a possible replay.
const WebhookTolerance = 3 * time.Minute

// Webhook event types Teller sends.
const (
	EventEnrollmentDisconnected      = "enrollment.disconnected"
	EventTransactionsProcessed       = "transactions.processed"
	EventNumberVerificationProcessed = "account.number_verification.processed"
	EventWebhookTest                 = "webhook.test"
)

var (
	// ErrWebhookSignature means no v1 signature matched the body.
	ErrWebhookSignature = errors.New("teller: webhook signature does not match")
	// ErrWebhookStale means the signed timestamp is outside WebhookTolerance.
	ErrWebhookStale = errors.New("teller: webhook timestamp is too old or in the future")
	// ErrWebhookType means a payload accessor was called on another event type.
	ErrWebhookType = errors.New("teller: webhook is a different event type")
)

// VerifyWebhook authenticates a webhook delivery. header is the
// Teller-Signature value, "t=<unix seconds>,v1=<hex>[,v1=<hex>…]"; each v1 is
// HMAC-SHA256 under secret of "<t>.<raw body>". Several v1 values appear while
// Teller rotates the secret, and any one matching passes. The timestamp must
// be within WebhookTolerance of now in either direction.
func VerifyWebhook(secret string, header string, body []byte, now time.Time) error {
	if secret == "" {
		return errors.New("teller: webhook secret is empty")
	}
	timestamp, sigs, err := parseSignatureHeader(header)
	if err != nil {
		return err
	}
	seconds, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return fmt.Errorf("teller: webhook timestamp %q: %w", timestamp, err)
	}
	age := now.Sub(time.Unix(seconds, 0))
	if age > WebhookTolerance || age < -WebhookTolerance {
		return fmt.Errorf("%w (signed %s ago)", ErrWebhookStale, age.Round(time.Second))
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	want := mac.Sum(nil)
	for _, sig := range sigs {
		got, err := hex.DecodeString(sig)
		if err != nil {
			continue
		}
		if hmac.Equal(got, want) {
			return nil
		}
	}
	return ErrWebhookSignature
}

// parseSignatureHeader splits a Teller-Signature header into its timestamp
// (exactly as sent, since it is part of the signed message) and v1 values.
func parseSignatureHeader(header string) (timestamp string, sigs []string, err error) {
	for _, part := range strings.Split(header, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch key {
		case "t":
			timestamp = value
		case "v1":
			sigs = append(sigs, value)
		}
	}
	if timestamp == "" {
		return "", nil, errors.New("teller: webhook signature header has no timestamp")
	}
	if len(sigs) == 0 {
		return "", nil, errors.New("teller: webhook signature header has no v1 signature")
	}
	return timestamp, sigs, nil
}

// Webhook is one Teller webhook delivery. Payload is kept raw; read it with
// the accessor for the event's Type.
type Webhook struct {
	// ID is Teller's unique id for the event, useful to ignore redeliveries.
	ID string `json:"id"`
	// Type is the event type, one of the Event… constants or a newer one.
	Type string `json:"type"`
	// Timestamp is when Teller created the event, as Teller formats it.
	Timestamp string `json:"timestamp"`
	// Payload is the event-specific body.
	Payload json.RawMessage `json:"payload"`
}

// ParseWebhook decodes a webhook body. Unknown event types decode fine; only
// malformed JSON is an error. Call VerifyWebhook first.
func ParseWebhook(body []byte) (Webhook, error) {
	var w Webhook
	if err := json.Unmarshal(body, &w); err != nil {
		return Webhook{}, fmt.Errorf("teller: decode webhook: %w", err)
	}
	return w, nil
}

// Time parses Timestamp as RFC 3339.
func (w Webhook) Time() (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, w.Timestamp)
	if err != nil {
		return time.Time{}, fmt.Errorf("teller: webhook timestamp: %w", err)
	}
	return t, nil
}

// EnrollmentDisconnected is the payload of an enrollment.disconnected event.
type EnrollmentDisconnected struct {
	// EnrollmentID is the enrollment whose bank login needs repair.
	EnrollmentID string `json:"enrollment_id"`
	// Reason is Teller's code for why, such as "disconnected.user_action.mfa_required".
	Reason string `json:"reason"`
}

// TransactionsProcessed is the payload of a transactions.processed event.
type TransactionsProcessed struct {
	// Transactions are the rows Teller finished enriching.
	Transactions []bankfeed.TellerTransaction `json:"transactions"`
}

// NumberVerificationProcessed is the payload of an
// account.number_verification.processed event.
type NumberVerificationProcessed struct {
	// AccountID is the account whose number verification finished.
	AccountID string `json:"account_id"`
	// Status is the outcome, such as "completed" or "expired".
	Status string `json:"status"`
}

// EnrollmentDisconnected decodes the payload of an enrollment.disconnected
// event, or returns ErrWebhookType for another type.
func (w Webhook) EnrollmentDisconnected() (EnrollmentDisconnected, error) {
	var p EnrollmentDisconnected
	if err := w.decodePayload(EventEnrollmentDisconnected, &p); err != nil {
		return EnrollmentDisconnected{}, err
	}
	return p, nil
}

// TransactionsProcessed decodes the payload of a transactions.processed
// event, or returns ErrWebhookType for another type.
func (w Webhook) TransactionsProcessed() (TransactionsProcessed, error) {
	var p TransactionsProcessed
	if err := w.decodePayload(EventTransactionsProcessed, &p); err != nil {
		return TransactionsProcessed{}, err
	}
	return p, nil
}

// NumberVerificationProcessed decodes the payload of an
// account.number_verification.processed event, or returns ErrWebhookType for
// another type.
func (w Webhook) NumberVerificationProcessed() (NumberVerificationProcessed, error) {
	var p NumberVerificationProcessed
	if err := w.decodePayload(EventNumberVerificationProcessed, &p); err != nil {
		return NumberVerificationProcessed{}, err
	}
	return p, nil
}

// decodePayload unmarshals the payload into dst when the event is of type want.
func (w Webhook) decodePayload(want string, dst any) error {
	if w.Type != want {
		return fmt.Errorf("%w: want %s, got %q", ErrWebhookType, want, w.Type)
	}
	if len(w.Payload) == 0 {
		return fmt.Errorf("teller: %s webhook has no payload", want)
	}
	if err := json.Unmarshal(w.Payload, dst); err != nil {
		return fmt.Errorf("teller: decode %s payload: %w", want, err)
	}
	return nil
}
