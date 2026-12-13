// SPDX-License-Identifier: MIT

package plaid

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
)

// Webhook types and codes the bank feed acts on.
const (
	WebhookTypeTransactions = "TRANSACTIONS"
	WebhookTypeItem         = "ITEM"

	WebhookSyncUpdatesAvailable  = "SYNC_UPDATES_AVAILABLE"
	WebhookItemError             = "ERROR"
	WebhookPendingDisconnect     = "PENDING_DISCONNECT"
	WebhookUserPermissionRevoked = "USER_PERMISSION_REVOKED"
	WebhookLoginRepaired         = "LOGIN_REPAIRED"
)

const (
	// webhookMaxAge is how old a webhook's signed iat may be.
	webhookMaxAge = 5 * time.Minute
	// webhookMaxSkew is how far in the future an iat may be, for clock drift.
	webhookMaxSkew = time.Minute
	// keyCacheTTL is how long a fetched verification key is trusted before
	// it is fetched again, so a key Plaid expires stops being used.
	keyCacheTTL = 24 * time.Hour
	// keyMissTTL is how long a key id Plaid could not supply is refused
	// without asking again: the webhook route is open to anyone, and each
	// unknown kid would otherwise cost a call to Plaid.
	keyMissTTL = time.Minute
	// maxKeyMisses bounds the refused-kid memory.
	maxKeyMisses = 256
)

// ErrWebhookRejected wraps every reason a webhook fails verification.
var ErrWebhookRejected = errors.New("plaid: webhook rejected")

// Webhook is a verified Plaid webhook body, reduced to what the feed uses.
type Webhook struct {
	Type   string `json:"webhook_type"`
	Code   string `json:"webhook_code"`
	ItemID string `json:"item_id"`
	Error  *struct {
		ErrorType string `json:"error_type"`
		ErrorCode string `json:"error_code"`
	} `json:"error,omitempty"`
	InitialUpdateComplete    bool `json:"initial_update_complete"`
	HistoricalUpdateComplete bool `json:"historical_update_complete"`
}

// ErrorCode is the webhook's error.error_code, or "".
func (w Webhook) ErrorCode() string {
	if w.Error == nil {
		return ""
	}
	return w.Error.ErrorCode
}

// ParseWebhook decodes a webhook body. Verify it first.
func ParseWebhook(body []byte) (Webhook, error) {
	var w Webhook
	if err := json.Unmarshal(body, &w); err != nil {
		return Webhook{}, fmt.Errorf("plaid: decode webhook: %w", err)
	}
	return w, nil
}

// JWK is a webhook verification key as /webhook_verification_key/get returns it.
type JWK struct {
	Alg       string `json:"alg"`
	Crv       string `json:"crv"`
	Kid       string `json:"kid"`
	Kty       string `json:"kty"`
	Use       string `json:"use"`
	X         string `json:"x"`
	Y         string `json:"y"`
	CreatedAt int64  `json:"created_at"`
	// ExpiredAt is set once Plaid has retired the key; a retired key verifies
	// nothing.
	ExpiredAt *int64 `json:"expired_at"`
}

// WebhookVerificationKey fetches the key Plaid signs webhooks with, by its id
// (/webhook_verification_key/get).
func (c *Client) WebhookVerificationKey(ctx context.Context, kid string) (JWK, error) {
	var resp struct {
		Key JWK `json:"key"`
	}
	if err := c.call(ctx, "/webhook_verification_key/get", map[string]string{"key_id": kid}, &resp); err != nil {
		return JWK{}, fmt.Errorf("plaid: webhook verification key: %w", err)
	}
	return resp.Key, nil
}

// PublicKey turns the JWK into an ECDSA P-256 public key, refusing anything
// that is not an unexpired ES256 signing key.
func (k JWK) PublicKey() (*ecdsa.PublicKey, error) {
	if k.Kty != "EC" || k.Crv != "P-256" || (k.Alg != "" && k.Alg != "ES256") {
		return nil, fmt.Errorf("plaid: verification key %s is not an ES256 key", k.Kid)
	}
	if k.ExpiredAt != nil {
		return nil, fmt.Errorf("plaid: verification key %s has expired", k.Kid)
	}
	x, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil || len(x) != 32 {
		return nil, fmt.Errorf("plaid: verification key %s: bad x coordinate", k.Kid)
	}
	y, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil || len(y) != 32 {
		return nil, fmt.Errorf("plaid: verification key %s: bad y coordinate", k.Kid)
	}
	point := append(append([]byte{4}, x...), y...)
	pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
	if err != nil {
		return nil, fmt.Errorf("plaid: verification key %s: %w", k.Kid, err)
	}
	return pub, nil
}

// KeyFetcher fetches a verification key by id; *Client.WebhookVerificationKey
// is one.
type KeyFetcher func(ctx context.Context, kid string) (JWK, error)

// Verifier checks the Plaid-Verification header of webhooks. It caches keys
// by id and is safe for concurrent use.
type Verifier struct {
	fetch KeyFetcher

	mu     sync.Mutex
	keys   map[string]cachedKey
	misses map[string]time.Time
}

type cachedKey struct {
	pub     *ecdsa.PublicKey
	fetched time.Time
}

// NewVerifier builds a Verifier that fetches unknown keys with fetch.
func NewVerifier(fetch KeyFetcher) *Verifier {
	return &Verifier{fetch: fetch, keys: map[string]cachedKey{}, misses: map[string]time.Time{}}
}

// jwtHeader is the JOSE header of the verification token.
type jwtHeader struct {
	Alg string `json:"alg"`
	Kid string `json:"kid"`
}

// jwtClaims are the verification token's claims.
type jwtClaims struct {
	IssuedAt          int64  `json:"iat"`
	RequestBodySHA256 string `json:"request_body_sha256"`
}

// Verify checks a webhook as Plaid documents: the header token is an ES256
// JWS signed by the key it names, issued no more than five minutes before
// now, and its request_body_sha256 claim is the SHA-256 of the exact body.
func (v *Verifier) Verify(ctx context.Context, header string, body []byte, now time.Time) error {
	parts := strings.Split(strings.TrimSpace(header), ".")
	if len(parts) != 3 {
		return fmt.Errorf("%w: malformed verification token", ErrWebhookRejected)
	}
	var h jwtHeader
	if err := decodeSegment(parts[0], &h); err != nil {
		return fmt.Errorf("%w: header: %v", ErrWebhookRejected, err)
	}
	// The algorithm is checked before any key is fetched.
	if h.Alg != "ES256" {
		return fmt.Errorf("%w: algorithm %q is not ES256", ErrWebhookRejected, h.Alg)
	}
	if h.Kid == "" {
		return fmt.Errorf("%w: no key id", ErrWebhookRejected)
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return fmt.Errorf("%w: malformed signature", ErrWebhookRejected)
	}
	pub, err := v.key(ctx, h.Kid, now)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrWebhookRejected, err)
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	// A JWS ES256 signature is the raw r||s pair, not ASN.1.
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, digest[:], r, s) {
		return fmt.Errorf("%w: bad signature", ErrWebhookRejected)
	}
	var claims jwtClaims
	if err := decodeSegment(parts[1], &claims); err != nil {
		return fmt.Errorf("%w: claims: %v", ErrWebhookRejected, err)
	}
	issued := time.Unix(claims.IssuedAt, 0)
	if claims.IssuedAt == 0 || now.Sub(issued) > webhookMaxAge || issued.Sub(now) > webhookMaxSkew {
		return fmt.Errorf("%w: token is too old or not yet valid", ErrWebhookRejected)
	}
	sum := sha256.Sum256(body)
	got := []byte(hex.EncodeToString(sum[:]))
	want := []byte(strings.ToLower(claims.RequestBodySHA256))
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return fmt.Errorf("%w: body does not match its signed hash", ErrWebhookRejected)
	}
	return nil
}

// key returns the cached key for kid, fetching it when unknown or stale. A
// kid Plaid could not supply is refused for keyMissTTL without asking again.
func (v *Verifier) key(ctx context.Context, kid string, now time.Time) (*ecdsa.PublicKey, error) {
	v.mu.Lock()
	if k, ok := v.keys[kid]; ok && now.Sub(k.fetched) < keyCacheTTL {
		v.mu.Unlock()
		return k.pub, nil
	}
	if missed, ok := v.misses[kid]; ok && now.Sub(missed) < keyMissTTL {
		v.mu.Unlock()
		return nil, fmt.Errorf("verification key %s is unknown", kid)
	}
	v.mu.Unlock()

	jwk, err := v.fetch(ctx, kid)
	var pub *ecdsa.PublicKey
	if err == nil {
		if jwk.Kid != kid {
			err = fmt.Errorf("plaid answered key %q for %q", jwk.Kid, kid)
		} else {
			pub, err = jwk.PublicKey()
		}
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil {
		delete(v.keys, kid)
		if len(v.misses) >= maxKeyMisses {
			clear(v.misses)
		}
		v.misses[kid] = now
		return nil, fmt.Errorf("verification key %s: %w", kid, err)
	}
	delete(v.misses, kid)
	v.keys[kid] = cachedKey{pub: pub, fetched: now}
	return pub, nil
}

func decodeSegment(seg string, out any) error {
	raw, err := base64.RawURLEncoding.DecodeString(seg)
	if err != nil {
		return fmt.Errorf("base64: %w", err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("json: %w", err)
	}
	return nil
}
