// SPDX-License-Identifier: MIT

package sharing

import (
	"crypto/ed25519"
	"encoding/binary"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

// Domain labels for member wraps.
const (
	wrapContextDomain = "cfshare/wrap-context/v1"
	wrapInfoDomain    = "cfshare/member-wrap-info/v1"
	wrapSigDomain     = "cfshare/member-wrap-sig/v1"
)

// Member wrap wire format, version 1:
//
//	0x01 ‖ HPKE enc (32) ‖ Ed25519 signature (64) ‖ HPKE ciphertext (80)
//
// The ciphertext seals lp(key ID) ‖ lp(version) ‖ lp(material), which is
// always 64 bytes, plus the 16-byte AES-GCM tag.
const (
	wrapFormatVersion = 1
	wrapEncSize       = 32
	wrapSigSize       = ed25519.SignatureSize
	wrapPayloadSize   = 3*4 + keyring.KeyIDSize + 4 + keyring.KeySize
	wrapCipherSize    = wrapPayloadSize + 16
	// MemberWrapSize is the exact size in bytes of a sealed member wrap.
	MemberWrapSize = 1 + wrapEncSize + wrapSigSize + wrapCipherSize
)

// WrapContext names exactly where a member wrap belongs. Its canonical
// encoding is bound into the HPKE info and the owner's signature, so a wrap
// presented under any other context fails to open.
type WrapContext struct {
	// ServerID identifies the sync server.
	ServerID string
	// OwnerUserID is the workspace owner's user ID on that server.
	OwnerUserID string
	// WorkspaceID is the workspace ID, unique per owner.
	WorkspaceID string
	// MemberUserID is the user the wrap is for.
	MemberUserID string
	// KeyVersion is the workspace key version being wrapped.
	KeyVersion uint32
}

// validate reports whether every field of the context is set.
func (c WrapContext) validate() error {
	if c.ServerID == "" || c.OwnerUserID == "" || c.WorkspaceID == "" || c.MemberUserID == "" {
		return fmt.Errorf("%w: wrap context has an empty field", ErrInvalidContext)
	}
	if c.KeyVersion == 0 {
		return fmt.Errorf("%w: wrap context key version is zero", ErrInvalidContext)
	}
	return nil
}

// encode returns the canonical, domain-separated encoding of the context:
//
//	lp("cfshare/wrap-context/v1") ‖ lp(ServerID) ‖ lp(OwnerUserID) ‖
//	lp(WorkspaceID) ‖ lp(MemberUserID) ‖ lp(KeyVersion as 4-byte big-endian)
func (c WrapContext) encode() []byte {
	return joinLengthPrefixed(
		[]byte(wrapContextDomain),
		[]byte(c.ServerID),
		[]byte(c.OwnerUserID),
		[]byte(c.WorkspaceID),
		[]byte(c.MemberUserID),
		uint32Bytes(c.KeyVersion),
	)
}

// wrapInfo is the HPKE info for a member wrap.
func wrapInfo(ctx WrapContext) []byte {
	return joinLengthPrefixed([]byte(wrapInfoDomain), ctx.encode())
}

// wrapSignedMessage is what the owner signs: the context, the member KEM
// key the wrap is sealed to, and the HPKE output.
func wrapSignedMessage(ctx WrapContext, memberKEM, enc, ciphertext []byte) []byte {
	return joinLengthPrefixed([]byte(wrapSigDomain), ctx.encode(), memberKEM, enc, ciphertext)
}

// SealMemberWrap seals the workspace key wk to member's KEM key and signs
// the result with owner's signing key. wk's version must equal
// ctx.KeyVersion. The result is MemberWrapSize bytes and safe to store on
// the server.
func SealMemberWrap(owner *AccountKeys, member PublicKeys, wk *keyring.WorkspaceKey, ctx WrapContext) ([]byte, error) {
	if owner.Destroyed() {
		return nil, fmt.Errorf("%w: owner keys have been destroyed", ErrInvalidKeys)
	}
	if err := member.Validate(); err != nil {
		return nil, fmt.Errorf("sharing: seal member wrap: member %w", err)
	}
	if err := ctx.validate(); err != nil {
		return nil, err
	}
	if wk.Destroyed() {
		return nil, fmt.Errorf("%w: workspace key has been destroyed", keyring.ErrInvalidKey)
	}
	if wk.Version() != ctx.KeyVersion {
		return nil, fmt.Errorf("%w: key is version %d, context names %d", ErrKeyVersionMismatch, wk.Version(), ctx.KeyVersion)
	}
	keyID := wk.KeyID()
	material := wk.Material()
	defer clearBytes(material)
	payload := joinLengthPrefixed(keyID[:], uint32Bytes(wk.Version()), material)
	defer clearBytes(payload)

	enc, ciphertext, err := keyring.SealForDevice(member.KEMPublic, payload, wrapInfo(ctx))
	if err != nil {
		return nil, fmt.Errorf("sharing: seal member wrap: %w", err)
	}
	if len(enc) != wrapEncSize || len(ciphertext) != wrapCipherSize {
		return nil, fmt.Errorf("sharing: seal member wrap: unexpected HPKE output sizes %d and %d", len(enc), len(ciphertext))
	}
	sig, err := owner.sign(wrapSignedMessage(ctx, member.KEMPublic, enc, ciphertext))
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, MemberWrapSize)
	out = append(out, wrapFormatVersion)
	out = append(out, enc...)
	out = append(out, sig...)
	out = append(out, ciphertext...)
	return out, nil
}

// OpenMemberWrap verifies and opens a wrap produced by SealMemberWrap. It
// checks the owner's signature against ownerSign — the owner signing key the
// member pinned when joining, never one freshly supplied by the server —
// before decrypting anything, then checks that the recovered key's version
// equals ctx.KeyVersion. Failures match ErrMalformed, ErrBadSignature,
// ErrAuthenticationFailed or ErrKeyVersionMismatch.
func OpenMemberWrap(member *AccountKeys, ownerSign []byte, wrapped []byte, ctx WrapContext) (*keyring.WorkspaceKey, error) {
	if member.Destroyed() {
		return nil, fmt.Errorf("%w: member keys have been destroyed", ErrInvalidKeys)
	}
	if len(ownerSign) != SignPublicKeySize {
		return nil, fmt.Errorf("%w: owner signing key is %d bytes, want %d", ErrInvalidKeys, len(ownerSign), SignPublicKeySize)
	}
	if err := ctx.validate(); err != nil {
		return nil, err
	}
	if len(wrapped) != MemberWrapSize {
		return nil, fmt.Errorf("%w: member wrap is %d bytes, want %d", ErrMalformed, len(wrapped), MemberWrapSize)
	}
	if wrapped[0] != wrapFormatVersion {
		return nil, fmt.Errorf("%w: member wrap format %d is not supported", ErrMalformed, wrapped[0])
	}
	rest := wrapped[1:]
	enc, rest := rest[:wrapEncSize], rest[wrapEncSize:]
	sig, ciphertext := rest[:wrapSigSize], rest[wrapSigSize:]

	if !ed25519.Verify(ed25519.PublicKey(ownerSign), wrapSignedMessage(ctx, member.public.KEMPublic, enc, ciphertext), sig) {
		return nil, fmt.Errorf("%w: member wrap", ErrBadSignature)
	}
	priv, err := member.kemPrivate()
	if err != nil {
		return nil, err
	}
	payload, err := keyring.OpenOnDevice(priv, enc, ciphertext, wrapInfo(ctx))
	if err != nil {
		return nil, fmt.Errorf("%w: open member wrap: %w", ErrAuthenticationFailed, err)
	}
	defer clearBytes(payload)
	parts, err := splitLengthPrefixed(payload, 3)
	if err != nil {
		return nil, fmt.Errorf("%w: member wrap payload: %v", ErrMalformed, err)
	}
	keyID, err := keyring.ParseKeyID(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: member wrap key id: %w", ErrMalformed, err)
	}
	if len(parts[1]) != 4 {
		return nil, fmt.Errorf("%w: member wrap version is %d bytes", ErrMalformed, len(parts[1]))
	}
	version := binary.BigEndian.Uint32(parts[1])
	wk, err := keyring.NewWorkspaceKeyFromMaterial(keyID, version, parts[2])
	if err != nil {
		return nil, fmt.Errorf("%w: member wrap key: %w", ErrMalformed, err)
	}
	if wk.Version() != ctx.KeyVersion {
		wk.Destroy()
		return nil, fmt.Errorf("%w: wrap holds version %d, context names %d", ErrKeyVersionMismatch, version, ctx.KeyVersion)
	}
	return wk, nil
}
