// SPDX-License-Identifier: MIT

// Package webpush builds Web Push messages: it encrypts a payload for one
// browser subscription (RFC 8291, the aes128gcm content coding of RFC 8188)
// and signs the request as this server (VAPID, RFC 8292).
//
// It does no network I/O. Request returns the *http.Request to send, so the
// caller owns the client, the timeout and what a failure means.
//
// # Where a message may go
//
// The endpoint is supplied by a browser and the server will POST to it, so it
// is checked against the push services browsers actually use (AllowedEndpoint).
// Anything else, including plain http and addresses inside a private network,
// is refused before a request is built.
package webpush

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// recordSize is the aes128gcm record size written in the header. One record
// holds the whole payload, which MaxPayload keeps well under it.
const recordSize = 4096

// MaxPayload is the longest plaintext Encrypt accepts. Push services cap a
// message near 4 KB; a notification's text is far shorter, and refusing more
// keeps one record enough.
const MaxPayload = 3000

// tokenLifetime is how long a VAPID token is valid. RFC 8292 allows at most
// 24 hours.
const tokenLifetime = 12 * time.Hour

var b64 = base64.RawURLEncoding

// Errors Request and its parts report.
var (
	// ErrEndpoint is returned for an endpoint that is not an https address of
	// a known push service.
	ErrEndpoint = errors.New("webpush: endpoint is not a known push service")
	// ErrSubscription is returned for subscription keys that do not decode.
	ErrSubscription = errors.New("webpush: subscription keys are not valid")
	// ErrPayload is returned for a payload longer than MaxPayload.
	ErrPayload = errors.New("webpush: payload is too long")
)

// Subscription is what a browser's PushSubscription holds: where to send, and
// the keys only that browser can decrypt with.
type Subscription struct {
	// Endpoint is the push service address for this browser.
	Endpoint string
	// P256DH is the browser's public key, base64url, uncompressed P-256.
	P256DH string
	// Auth is the browser's 16-byte authentication secret, base64url.
	Auth string
}

// pushHosts are the push services of Safari, Chrome and Edge on Android and
// desktop, Firefox, and Edge on Windows. A leading dot matches any subdomain.
var pushHosts = []string{
	".push.apple.com",
	"fcm.googleapis.com",
	"updates.push.services.mozilla.com",
	".notify.windows.com",
}

// AllowedEndpoint reports whether endpoint is an https address, on the default
// port, of a push service browsers use.
func AllowedEndpoint(endpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range pushHosts {
		if suffix, wild := strings.CutPrefix(h, "."); wild {
			if label, ok := strings.CutSuffix(host, h); ok && label != "" && suffix != "" {
				return true
			}
		} else if host == h {
			return true
		}
	}
	return false
}

// Keys is the server's VAPID identity: a P-256 key pair. The public half is
// what a browser subscribes with, so changing it ends every subscription.
type Keys struct {
	private *ecdsa.PrivateKey
	public  []byte // uncompressed point, 65 bytes
}

// GenerateKeys makes a new VAPID key pair.
func GenerateKeys() (Keys, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return Keys{}, fmt.Errorf("webpush: generate keys: %w", err)
	}
	return keysFrom(k)
}

// ParseKeys reads a key pair from the private key GenerateKeys' Private
// returned.
func ParseKeys(private string) (Keys, error) {
	raw, err := b64.DecodeString(strings.TrimSpace(private))
	if err != nil {
		return Keys{}, fmt.Errorf("webpush: decode private key: %w", err)
	}
	k, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		return Keys{}, fmt.Errorf("webpush: parse private key: %w", err)
	}
	return keysFrom(k)
}

func keysFrom(k *ecdsa.PrivateKey) (Keys, error) {
	pub, err := k.PublicKey.Bytes()
	if err != nil {
		return Keys{}, fmt.Errorf("webpush: encode public key: %w", err)
	}
	return Keys{private: k, public: pub}, nil
}

// Private is the private key, base64url, for storing. Treat it as a secret.
func (k Keys) Private() (string, error) {
	raw, err := k.private.Bytes()
	if err != nil {
		return "", fmt.Errorf("webpush: encode private key: %w", err)
	}
	return b64.EncodeToString(raw), nil
}

// Public is the public key, base64url, as a browser's
// pushManager.subscribe({applicationServerKey}) takes it.
func (k Keys) Public() string { return b64.EncodeToString(k.public) }

// Valid reports whether k holds a key pair.
func (k Keys) Valid() bool { return k.private != nil }

// Message is one notification to deliver.
type Message struct {
	// Payload is the plaintext the browser's service worker receives.
	Payload []byte
	// TTL is how long the push service keeps the message for a device that is
	// offline. Zero means deliver now or drop it.
	TTL time.Duration
	// Topic, when set, lets a newer message replace an undelivered older one
	// with the same topic (at most 32 URL-safe characters).
	Topic string
}

// Request builds the POST that delivers m to sub, signed as keys with contact
// as the VAPID subject (a mailto: or https: address the push service can reach
// the operator at). now stamps the token.
func Request(sub Subscription, keys Keys, contact string, m Message, now time.Time) (*http.Request, error) {
	if !AllowedEndpoint(sub.Endpoint) {
		return nil, ErrEndpoint
	}
	body, err := Encrypt(sub, m.Payload)
	if err != nil {
		return nil, err
	}
	token, err := vapidToken(sub.Endpoint, keys, contact, now)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, sub.Endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("webpush: build request: %w", err)
	}
	req.Header.Set("Authorization", "vapid t="+token+", k="+keys.Public())
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(m.TTL/time.Second)))
	if m.Topic != "" {
		req.Header.Set("Topic", m.Topic)
	}
	return req, nil
}

// Encrypt seals payload for sub with a fresh sender key and salt.
func Encrypt(sub Subscription, payload []byte) ([]byte, error) {
	sender, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webpush: generate sender key: %w", err)
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("webpush: generate salt: %w", err)
	}
	return encrypt(sub, payload, sender, salt)
}

// encrypt is Encrypt with the sender key and salt given, so a test can
// reproduce RFC 8291's worked example.
func encrypt(sub Subscription, payload []byte, sender *ecdh.PrivateKey, salt []byte) ([]byte, error) {
	if len(payload) > MaxPayload {
		return nil, ErrPayload
	}
	uaPublic, err := b64.DecodeString(strings.TrimRight(strings.TrimSpace(sub.P256DH), "="))
	if err != nil {
		return nil, ErrSubscription
	}
	auth, err := b64.DecodeString(strings.TrimRight(strings.TrimSpace(sub.Auth), "="))
	if err != nil || len(auth) != 16 {
		return nil, ErrSubscription
	}
	receiver, err := ecdh.P256().NewPublicKey(uaPublic)
	if err != nil {
		return nil, ErrSubscription
	}
	shared, err := sender.ECDH(receiver)
	if err != nil {
		return nil, ErrSubscription
	}
	asPublic := sender.PublicKey().Bytes()

	// RFC 8291 §3.4: mix the browser's auth secret and both public keys in.
	prkKey, err := hkdf.Extract(sha256.New, shared, auth)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive key: %w", err)
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(uaPublic)+string(asPublic), 32)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive key: %w", err)
	}
	// RFC 8188 §2.2–2.3: the content key and nonce.
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive key: %w", err)
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive key: %w", err)
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, fmt.Errorf("webpush: derive nonce: %w", err)
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, fmt.Errorf("webpush: cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("webpush: cipher: %w", err)
	}

	// Header: salt, record size, key id length, key id (the sender's public key).
	out := make([]byte, 0, 16+4+1+len(asPublic)+len(payload)+1+gcm.Overhead())
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(asPublic)))
	out = append(out, asPublic...)
	// 0x02 marks the last (here the only) record.
	plain := append(append(make([]byte, 0, len(payload)+1), payload...), 0x02)
	return gcm.Seal(out, nonce, plain, nil), nil
}

// vapidToken signs the ES256 token that tells the push service who is sending.
func vapidToken(endpoint string, keys Keys, contact string, now time.Time) (string, error) {
	if !keys.Valid() {
		return "", errors.New("webpush: no signing keys")
	}
	u, err := url.Parse(endpoint)
	if err != nil {
		return "", ErrEndpoint
	}
	header := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{
		"aud": u.Scheme + "://" + u.Host,
		"exp": now.Add(tokenLifetime).Unix(),
		"sub": contact,
	})
	if err != nil {
		return "", fmt.Errorf("webpush: encode token: %w", err)
	}
	signing := header + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, keys.private, digest[:])
	if err != nil {
		return "", fmt.Errorf("webpush: sign token: %w", err)
	}
	// JWS wants r and s as two fixed 32-byte integers, not ASN.1.
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}

// ValidContact reports whether contact can be a VAPID subject: a mailto: or
// https: address. Apple's push service rejects a token without one.
func ValidContact(contact string) bool {
	u, err := url.Parse(strings.TrimSpace(contact))
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "mailto":
		return strings.Contains(u.Opaque, "@")
	case "https":
		return u.Host != ""
	}
	return false
}
