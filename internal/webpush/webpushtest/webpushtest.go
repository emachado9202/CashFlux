// SPDX-License-Identifier: MIT

// Package webpushtest stands in for a browser and its push service in tests:
// it makes a subscription whose private half it keeps, checks the signature
// a push service checks, and opens a message the way the browser does.
package webpushtest

import (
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
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/webpush"
)

var b64 = base64.RawURLEncoding

// Browser is a subscribed browser: the subscription a server stores, and the
// keys only the browser holds.
type Browser struct {
	// Subscription is what the browser hands the server.
	Subscription webpush.Subscription
	private      *ecdh.PrivateKey
	auth         []byte
}

// NewBrowser subscribes a browser at endpoint.
func NewBrowser(endpoint string) (*Browser, error) {
	private, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("webpushtest: browser key: %w", err)
	}
	auth := make([]byte, 16)
	if _, err := rand.Read(auth); err != nil {
		return nil, fmt.Errorf("webpushtest: auth secret: %w", err)
	}
	return &Browser{private: private, auth: auth, Subscription: webpush.Subscription{Endpoint: endpoint,
		P256DH: b64.EncodeToString(private.PublicKey().Bytes()), Auth: b64.EncodeToString(auth)}}, nil
}

// Open decrypts a message body (RFC 8291) and returns what the service
// worker would read.
func (b *Browser) Open(body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("webpushtest: body shorter than its header")
	}
	salt, idLen := body[:16], int(body[20])
	if rs := binary.BigEndian.Uint32(body[16:20]); int(rs) < len(body)-21-idLen {
		return nil, fmt.Errorf("webpushtest: record size %d is smaller than the message", rs)
	}
	if len(body) < 21+idLen {
		return nil, errors.New("webpushtest: body shorter than its key")
	}
	senderRaw, sealed := body[21:21+idLen], body[21+idLen:]
	sender, err := ecdh.P256().NewPublicKey(senderRaw)
	if err != nil {
		return nil, fmt.Errorf("webpushtest: sender key: %w", err)
	}
	shared, err := b.private.ECDH(sender)
	if err != nil {
		return nil, fmt.Errorf("webpushtest: shared secret: %w", err)
	}
	prkKey, err := hkdf.Extract(sha256.New, shared, b.auth)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(b.private.PublicKey().Bytes())+string(senderRaw), 32)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, fmt.Errorf("webpushtest: open: %w", err)
	}
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, errors.New("webpushtest: last record is not marked")
	}
	return plain[:len(plain)-1], nil
}

// Claims are the claims of a VAPID token.
type Claims struct {
	Aud string `json:"aud"`
	Exp int64  `json:"exp"`
	Sub string `json:"sub"`
}

// Verify checks a request the way a push service does: the VAPID token is
// signed by the key it names, is for this push service, has not expired at
// now and expires within a day, and the body is aes128gcm. It returns the
// claims and the public key (base64url) the request was signed with.
func Verify(r *http.Request, now time.Time) (Claims, string, error) {
	if got := r.Header.Get("Content-Encoding"); got != "aes128gcm" {
		return Claims{}, "", fmt.Errorf("webpushtest: Content-Encoding = %q", got)
	}
	if r.Header.Get("TTL") == "" {
		return Claims{}, "", errors.New("webpushtest: no TTL header")
	}
	rest, ok := strings.CutPrefix(r.Header.Get("Authorization"), "vapid t=")
	if !ok {
		return Claims{}, "", errors.New("webpushtest: no vapid Authorization")
	}
	token, key, ok := strings.Cut(rest, ", k=")
	if !ok {
		return Claims{}, "", errors.New("webpushtest: Authorization names no key")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, "", errors.New("webpushtest: token is not three parts")
	}
	point, err := b64.DecodeString(key)
	if err != nil || len(point) != 65 || point[0] != 4 {
		return Claims{}, "", errors.New("webpushtest: key is not an uncompressed P-256 point")
	}
	public := ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(point[1:33]), Y: new(big.Int).SetBytes(point[33:])}
	sig, err := b64.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		return Claims{}, "", errors.New("webpushtest: signature is not r and s of 32 bytes each")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&public, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return Claims{}, "", errors.New("webpushtest: signature does not verify")
	}
	raw, err := b64.DecodeString(parts[1])
	if err != nil {
		return Claims{}, "", fmt.Errorf("webpushtest: claims: %w", err)
	}
	var c Claims
	if err := json.Unmarshal(raw, &c); err != nil {
		return Claims{}, "", fmt.Errorf("webpushtest: claims: %w", err)
	}
	if want := r.URL.Scheme + "://" + r.URL.Host; c.Aud != want {
		return Claims{}, "", fmt.Errorf("webpushtest: aud = %q, want %q", c.Aud, want)
	}
	if exp := time.Unix(c.Exp, 0); !exp.After(now) || exp.Sub(now) > 24*time.Hour {
		return Claims{}, "", fmt.Errorf("webpushtest: token expires %v from now", exp.Sub(now))
	}
	return c, key, nil
}
