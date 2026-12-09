// SPDX-License-Identifier: MIT

package sharing

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

// EnvelopeMarker begins every shared-workspace payload envelope. It differs
// from the passcode cryptobox marker "\x00cf1\x00", and like it is invalid
// UTF-8 and can never start a JSON document.
const EnvelopeMarker = "\x00cf2\x00"

// Payload purposes. Each seals under its own subkey of the workspace key.
const (
	// PurposeBatch seals a sync change batch (random nonce).
	PurposeBatch = "batch"
	// PurposeSnapshot seals a workspace snapshot (random nonce).
	PurposeSnapshot = "snapshot"
	// PurposeBlob seals an attachment. Its nonce is derived from the
	// authenticated data and plaintext, so identical attachments produce
	// identical envelopes within one workspace and key version.
	PurposeBlob = "blob"
)

// HKDF labels for payload subkeys. They are distinct from every keyring
// label, so sharing payloads never share a key with local data.
const (
	subkeyPayloadPrefix = "cfshare/payload/"
	subkeyPayloadSuffix = "/v1"
	subkeyBlobNonce     = "cfshare/payload/blob-nonce/v1"
	payloadScopeDomain  = "cfshare/payload-scope/v1"
)

// Envelope wire format, version 1:
//
//	"\x00cf2\x00" ‖ 0x01 ‖ key version (4, big-endian) ‖ key ID (16) ‖
//	nonce (12) ‖ AES-256-GCM ciphertext and tag
//
// The header is everything before the nonce. The AES-GCM authenticated data
// is canonical(PayloadScope) ‖ header.
const (
	envelopeFormatVersion = 1
	envelopeHeaderSize    = len(EnvelopeMarker) + 1 + 4 + keyring.KeyIDSize
	gcmTagSize            = 16
	// minEnvelopeSize is the size of an envelope sealing an empty plaintext.
	minEnvelopeSize = envelopeHeaderSize + keyring.NonceSize + gcmTagSize
)

// PayloadScope names where a payload belongs. It is bound into the
// authenticated data, so a payload moved to another server, owner,
// workspace or purpose fails to open. Every field is required.
type PayloadScope struct {
	// ServerID identifies the sync server.
	ServerID string
	// OwnerUserID is the workspace owner's user ID; data stays keyed by the
	// owner even when a member writes it.
	OwnerUserID string
	// WorkspaceID is the workspace ID, unique per owner.
	WorkspaceID string
	// Purpose is PurposeBatch, PurposeSnapshot or PurposeBlob.
	Purpose string
}

// validate reports whether every field is set and the purpose is known.
func (s PayloadScope) validate() error {
	if s.ServerID == "" || s.OwnerUserID == "" || s.WorkspaceID == "" {
		return fmt.Errorf("%w: payload scope has an empty field", ErrInvalidContext)
	}
	switch s.Purpose {
	case PurposeBatch, PurposeSnapshot, PurposeBlob:
		return nil
	default:
		return fmt.Errorf("%w: unknown payload purpose %q", ErrInvalidContext, s.Purpose)
	}
}

// encode returns the canonical, domain-separated encoding of the scope.
func (s PayloadScope) encode() []byte {
	return joinLengthPrefixed(
		[]byte(payloadScopeDomain),
		[]byte(s.ServerID),
		[]byte(s.OwnerUserID),
		[]byte(s.WorkspaceID),
		[]byte(s.Purpose),
	)
}

// IsSharedEnvelope reports whether data starts with EnvelopeMarker. It is a
// cheap format check, not a validity check: OpenPayload still authenticates.
func IsSharedEnvelope(data []byte) bool {
	return bytes.HasPrefix(data, []byte(EnvelopeMarker))
}

// envelopeHeader builds the header for a key version and ID.
func envelopeHeader(version uint32, keyID keyring.KeyID) []byte {
	out := make([]byte, 0, envelopeHeaderSize)
	out = append(out, EnvelopeMarker...)
	out = append(out, envelopeFormatVersion)
	out = append(out, uint32Bytes(version)...)
	out = append(out, keyID[:]...)
	return out
}

// payloadAAD is the authenticated data for an envelope.
func payloadAAD(scope PayloadScope, header []byte) []byte {
	return append(scope.encode(), header...)
}

// payloadAEAD returns the AES-256-GCM AEAD for scope's purpose under wk.
func payloadAEAD(wk *keyring.WorkspaceKey, purpose string) (cipher.AEAD, error) {
	subkey, err := wk.DeriveSubkey(subkeyPayloadPrefix + purpose + subkeyPayloadSuffix)
	if err != nil {
		return nil, fmt.Errorf("sharing: derive payload subkey: %w", err)
	}
	defer clearBytes(subkey)
	block, err := aes.NewCipher(subkey)
	if err != nil {
		return nil, fmt.Errorf("sharing: create AES cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("sharing: create GCM: %w", err)
	}
	return aead, nil
}

// blobNonce derives the deterministic blob nonce:
// HMAC-SHA256(blob-nonce subkey, lp(aad) ‖ lp(plaintext)) truncated to the
// GCM nonce size. Binding the AAD keeps a nonce from ever repeating under
// the same key with different authenticated data.
func blobNonce(wk *keyring.WorkspaceKey, aad, plaintext []byte) ([]byte, error) {
	key, err := wk.DeriveSubkey(subkeyBlobNonce)
	if err != nil {
		return nil, fmt.Errorf("sharing: derive blob nonce subkey: %w", err)
	}
	defer clearBytes(key)
	mac := hmac.New(sha256.New, key)
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(aad)))
	mac.Write(lenBuf[:])
	mac.Write(aad)
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(plaintext)))
	mac.Write(lenBuf[:])
	mac.Write(plaintext)
	return mac.Sum(nil)[:keyring.NonceSize], nil
}

// SealPayload encrypts plain under wk for scope and returns the envelope.
// Batches and snapshots get a fresh random nonce; blobs get a nonce derived
// from the authenticated data and plaintext, so the same attachment sealed
// twice in the same workspace under the same key version yields identical
// bytes (and therefore one content address).
func SealPayload(wk *keyring.WorkspaceKey, scope PayloadScope, plain []byte) ([]byte, error) {
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if wk.Destroyed() {
		return nil, fmt.Errorf("%w: workspace key has been destroyed", keyring.ErrInvalidKey)
	}
	header := envelopeHeader(wk.Version(), wk.KeyID())
	aad := payloadAAD(scope, header)
	aead, err := payloadAEAD(wk, scope.Purpose)
	if err != nil {
		return nil, err
	}
	var nonce []byte
	if scope.Purpose == PurposeBlob {
		nonce, err = blobNonce(wk, aad, plain)
		if err != nil {
			return nil, err
		}
	} else {
		nonce = make([]byte, keyring.NonceSize)
		if _, err := rand.Read(nonce); err != nil {
			return nil, fmt.Errorf("sharing: read nonce: %w", err)
		}
	}
	out := make([]byte, 0, len(header)+len(nonce)+len(plain)+aead.Overhead())
	out = append(out, header...)
	out = append(out, nonce...)
	return aead.Seal(out, nonce, plain, aad), nil
}

// OpenPayload authenticates and decrypts an envelope produced by
// SealPayload. keys returns the workspace key for the version the envelope
// names, which lets data sealed before a rotation stay readable; its error
// is returned wrapped. The returned key must carry that version and the
// envelope's key ID. OpenPayload never destroys keys it is given. Failures
// match ErrMalformed, ErrKeyVersionMismatch or ErrAuthenticationFailed.
func OpenPayload(keys func(version uint32) (*keyring.WorkspaceKey, error), scope PayloadScope, sealed []byte) ([]byte, error) {
	if keys == nil {
		return nil, fmt.Errorf("sharing: open payload: key lookup is nil")
	}
	if err := scope.validate(); err != nil {
		return nil, err
	}
	if !IsSharedEnvelope(sealed) {
		return nil, fmt.Errorf("%w: not a shared envelope", ErrMalformed)
	}
	if len(sealed) < minEnvelopeSize {
		return nil, fmt.Errorf("%w: envelope is %d bytes, too short", ErrMalformed, len(sealed))
	}
	if sealed[len(EnvelopeMarker)] != envelopeFormatVersion {
		return nil, fmt.Errorf("%w: envelope format %d is not supported", ErrMalformed, sealed[len(EnvelopeMarker)])
	}
	header := sealed[:envelopeHeaderSize]
	version := binary.BigEndian.Uint32(header[len(EnvelopeMarker)+1:])
	if version == 0 {
		return nil, fmt.Errorf("%w: envelope key version is zero", ErrMalformed)
	}
	keyID, err := keyring.ParseKeyID(header[len(EnvelopeMarker)+5:])
	if err != nil {
		return nil, fmt.Errorf("%w: envelope key id: %w", ErrMalformed, err)
	}
	wk, err := keys(version)
	if err != nil {
		return nil, fmt.Errorf("sharing: look up key version %d: %w", version, err)
	}
	if wk.Destroyed() {
		return nil, fmt.Errorf("%w: no usable key for version %d", keyring.ErrInvalidKey, version)
	}
	if wk.Version() != version || wk.KeyID() != keyID {
		return nil, fmt.Errorf("%w: envelope names version %d key %s, lookup returned version %d key %s",
			ErrKeyVersionMismatch, version, keyID, wk.Version(), wk.KeyID())
	}
	aad := payloadAAD(scope, header)
	aead, err := payloadAEAD(wk, scope.Purpose)
	if err != nil {
		return nil, err
	}
	nonce := sealed[envelopeHeaderSize : envelopeHeaderSize+keyring.NonceSize]
	plain, err := aead.Open(nil, nonce, sealed[envelopeHeaderSize+keyring.NonceSize:], aad)
	if err != nil {
		return nil, fmt.Errorf("%w: open payload: %w", ErrAuthenticationFailed, &keyring.AuthenticationError{Operation: "open shared payload", Err: err})
	}
	if scope.Purpose == PurposeBlob {
		want, err := blobNonce(wk, aad, plain)
		if err != nil {
			clearBytes(plain)
			return nil, err
		}
		if !hmac.Equal(nonce, want) {
			clearBytes(plain)
			return nil, fmt.Errorf("%w: %w", ErrAuthenticationFailed, &keyring.AuthenticationError{Operation: "check blob nonce"})
		}
	}
	return plain, nil
}
