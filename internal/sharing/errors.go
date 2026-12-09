// SPDX-License-Identifier: MIT

package sharing

import "errors"

// Sentinel errors returned by this package. Use errors.Is to test for them.
var (
	// ErrInvalidKeys reports account key material that is malformed, of the
	// wrong size, or destroyed.
	ErrInvalidKeys = errors.New("sharing: invalid account keys")
	// ErrMalformed reports a wrap, envelope or invite that cannot be parsed.
	ErrMalformed = errors.New("sharing: malformed input")
	// ErrBadSignature reports a member wrap whose owner signature does not
	// verify against the pinned owner signing key.
	ErrBadSignature = errors.New("sharing: owner signature does not verify")
	// ErrAuthenticationFailed reports a decryption failure: wrong key, wrong
	// context or authenticated data, or tampered ciphertext. Errors carrying
	// it also match keyring.ErrAuthenticationFailed.
	ErrAuthenticationFailed = errors.New("sharing: authentication failed")
	// ErrKeyVersionMismatch reports a workspace key whose version or key ID
	// differs from the one the context or envelope names.
	ErrKeyVersionMismatch = errors.New("sharing: workspace key version mismatch")
	// ErrInvalidContext reports a WrapContext or PayloadScope that is
	// incomplete or names an unknown purpose.
	ErrInvalidContext = errors.New("sharing: invalid context")
)
