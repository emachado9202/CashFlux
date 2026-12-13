// SPDX-License-Identifier: MIT

package teller

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
)

// ErrSignatureInvalid means none of the Teller Connect signatures matched the
// enrollment details, so the access token must not be trusted.
var ErrSignatureInvalid = errors.New("teller: connect signature does not match")

// VerifyConnectSignatures checks the signatures Teller Connect's onSuccess
// returned when it was opened with a server-generated nonce. Each signature
// is Ed25519 by the application's token signing key over
//
//	nonce.accessToken.userID.enrollmentID.environment
//
// and the enrollment is genuine when any one of them verifies (Teller may sign
// with more than one key during a rotation).
//
// Teller describes the scheme as "ED25519 with a SHA-256 digest", which can be
// read two ways: plain Ed25519 over the message (Ed25519 hashes internally) or
// Ed25519 over the message's SHA-256 digest. Both are accepted; neither weakens
// the check, because each still needs a valid signature from the signing key.
//
// signingKey is the public key from the Teller dashboard, as base64 of the raw
// 32-byte key or as a PEM or base64 DER SubjectPublicKeyInfo. Signatures are
// base64 (standard or URL alphabet, padded or not).
func VerifyConnectSignatures(signingKey string, sigs []string, nonce, accessToken, userID, enrollmentID, environment string) error {
	pub, err := parseSigningKey(signingKey)
	if err != nil {
		return err
	}
	if len(sigs) == 0 {
		return fmt.Errorf("%w: no signatures were given", ErrSignatureInvalid)
	}
	for _, field := range []struct{ name, value string }{
		{"nonce", nonce}, {"access token", accessToken}, {"user id", userID},
		{"enrollment id", enrollmentID}, {"environment", environment},
	} {
		if field.value == "" {
			return fmt.Errorf("teller: connect signature: %s is empty", field.name)
		}
	}

	message := []byte(strings.Join([]string{nonce, accessToken, userID, enrollmentID, environment}, "."))
	digest := sha256.Sum256(message)
	for _, encoded := range sigs {
		sig, err := decodeBase64(encoded)
		if err != nil || len(sig) != ed25519.SignatureSize {
			continue
		}
		if ed25519.Verify(pub, message, sig) || ed25519.Verify(pub, digest[:], sig) {
			return nil
		}
	}
	return ErrSignatureInvalid
}

// parseSigningKey reads an Ed25519 public key from base64 raw bytes, PEM, or
// base64 DER SubjectPublicKeyInfo. The result is always exactly 32 bytes,
// which ed25519.Verify requires (it panics otherwise).
func parseSigningKey(s string) (ed25519.PublicKey, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, errors.New("teller: signing key is empty")
	}
	var der []byte
	if block, _ := pem.Decode([]byte(s)); block != nil {
		der = block.Bytes
	} else {
		raw, err := decodeBase64(s)
		if err != nil {
			return nil, fmt.Errorf("teller: signing key is not base64 or PEM: %w", err)
		}
		if len(raw) == ed25519.PublicKeySize {
			return ed25519.PublicKey(raw), nil
		}
		der = raw
	}
	parsed, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("teller: signing key: %w", err)
	}
	pub, ok := parsed.(ed25519.PublicKey)
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, fmt.Errorf("teller: signing key is %T, not an Ed25519 public key", parsed)
	}
	return pub, nil
}

// decodeBase64 accepts the standard and URL alphabets, padded or not.
func decodeBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	var lastErr error
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	} {
		b, err := enc.DecodeString(s)
		if err == nil {
			return b, nil
		}
		lastErr = err
	}
	return nil, lastErr
}
