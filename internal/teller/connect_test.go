// SPDX-License-Identifier: MIT

package teller

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestVerifyConnectSignatures(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	_, otherPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatalf("marshal public key: %v", err)
	}

	const (
		nonce        = "nonce_123"
		token        = "token_abc"
		userID       = "usr_1"
		enrollmentID = "enr_1"
		environment  = "development"
	)
	message := []byte(strings.Join([]string{nonce, token, userID, enrollmentID, environment}, "."))
	digest := sha256.Sum256(message)
	b64 := base64.StdEncoding.EncodeToString

	rawSig := b64(ed25519.Sign(priv, message))
	digestSig := b64(ed25519.Sign(priv, digest[:]))
	urlSig := base64.RawURLEncoding.EncodeToString(ed25519.Sign(priv, message))
	foreignSig := b64(ed25519.Sign(otherPriv, message))

	rawKey := b64(pub)
	pemKey := string(pemBlock("PUBLIC KEY", spki))
	derKey := b64(spki)

	tests := []struct {
		name    string
		key     string
		sigs    []string
		nonce   string
		env     string
		wantErr error // nil means success; errAny means any error
	}{
		{"signature over the message", rawKey, []string{rawSig}, nonce, environment, nil},
		{"signature over the SHA-256 digest", rawKey, []string{digestSig}, nonce, environment, nil},
		{"URL-safe unpadded signature", rawKey, []string{urlSig}, nonce, environment, nil},
		{"PEM public key", pemKey, []string{rawSig}, nonce, environment, nil},
		{"base64 DER public key", derKey, []string{rawSig}, nonce, environment, nil},
		{"one good signature among bad ones", rawKey, []string{"!!", b64([]byte("short")), foreignSig, rawSig}, nonce, environment, nil},
		{"wrong nonce", rawKey, []string{rawSig, digestSig}, "nonce_other", environment, ErrSignatureInvalid},
		{"wrong environment", rawKey, []string{rawSig, digestSig}, nonce, "sandbox", ErrSignatureInvalid},
		{"signed by another key", rawKey, []string{foreignSig}, nonce, environment, ErrSignatureInvalid},
		{"no signatures", rawKey, nil, nonce, environment, ErrSignatureInvalid},
		{"empty nonce", rawKey, []string{rawSig}, "", environment, errAny},
		{"empty key", "", []string{rawSig}, nonce, environment, errAny},
		{"key of the wrong length does not panic", b64(pub[:31]), []string{rawSig}, nonce, environment, errAny},
		{"key that is not base64", "%%%", []string{rawSig}, nonce, environment, errAny},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := VerifyConnectSignatures(tt.key, tt.sigs, tt.nonce, token, userID, enrollmentID, tt.env)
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

// errAny marks a table case that must fail with any error.
var errAny = errors.New("any error")
