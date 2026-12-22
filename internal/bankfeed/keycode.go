// SPDX-License-Identifier: MIT

package bankfeed

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
)

// keyCodePrefix starts a recovery code, so a person and the server's command
// can both tell it from any other code.
const keyCodePrefix = "bk1."

const (
	inboxPublicKeySize = 32
	keyCodeCheckSize   = 4
)

// ErrKeyCode is returned for a recovery code that is not whole.
var ErrKeyCode = errors.New("bankfeed: this is not a complete bank recovery code")

// KeyCode writes an inbox public key as the recovery code a person copies from
// the app to the server's operator. It holds the whole key, which is no secret,
// and a checksum, so a cut or mistyped code is refused rather than registered
// as a key nobody holds.
func KeyCode(publicKey []byte) string {
	sum := sha256.Sum256(publicKey)
	return keyCodePrefix + base64.RawURLEncoding.EncodeToString(append(bytes.Clone(publicKey), sum[:keyCodeCheckSize]...))
}

// ParseKeyCode reads the inbox public key out of a recovery code.
func ParseKeyCode(code string) ([]byte, error) {
	body, ok := strings.CutPrefix(strings.TrimSpace(code), keyCodePrefix)
	if !ok {
		return nil, ErrKeyCode
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(body)
	if err != nil || len(raw) != inboxPublicKeySize+keyCodeCheckSize {
		return nil, ErrKeyCode
	}
	key, check := raw[:inboxPublicKeySize], raw[inboxPublicKeySize:]
	if sum := sha256.Sum256(key); !bytes.Equal(sum[:keyCodeCheckSize], check) {
		return nil, ErrKeyCode
	}
	return key, nil
}
