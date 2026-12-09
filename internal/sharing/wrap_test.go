// SPDX-License-Identifier: MIT

package sharing

import (
	"errors"
	"testing"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

func baseWrapContext(version uint32) WrapContext {
	return WrapContext{ServerID: "srv", OwnerUserID: "owner", WorkspaceID: "ws", MemberUserID: "ana", KeyVersion: version}
}

func TestMemberWrapRoundTrip(t *testing.T) {
	owner, member := mustAccountKeys(t), mustAccountKeys(t)
	v1, v2 := mustWorkspaceKeys(t)
	for _, wk := range []*keyring.WorkspaceKey{v1, v2} {
		ctx := baseWrapContext(wk.Version())
		wrapped, err := SealMemberWrap(owner, member.Public(), wk, ctx)
		if err != nil {
			t.Fatalf("SealMemberWrap v%d: %v", wk.Version(), err)
		}
		if len(wrapped) != MemberWrapSize {
			t.Fatalf("wrap is %d bytes, want %d", len(wrapped), MemberWrapSize)
		}
		got, err := OpenMemberWrap(member, owner.Public().SignPublic, wrapped, ctx)
		if err != nil {
			t.Fatalf("OpenMemberWrap v%d: %v", wk.Version(), err)
		}
		if !sameKey(got, wk) {
			t.Fatalf("opened key differs from sealed key at v%d", wk.Version())
		}
		got.Destroy()
	}
}

func TestOpenMemberWrapRejects(t *testing.T) {
	owner, member, other := mustAccountKeys(t), mustAccountKeys(t), mustAccountKeys(t)
	v1, _ := mustWorkspaceKeys(t)
	ctx := baseWrapContext(1)
	wrapped, err := SealMemberWrap(owner, member.Public(), v1, ctx)
	if err != nil {
		t.Fatalf("SealMemberWrap: %v", err)
	}
	ownerSign := owner.Public().SignPublic
	withCtx := func(f func(*WrapContext)) WrapContext { c := ctx; f(&c); return c }
	tests := []struct {
		name      string
		member    *AccountKeys
		ownerSign []byte
		wrapped   []byte
		ctx       WrapContext
		want      error
	}{
		{"wrong member keys", other, ownerSign, wrapped, ctx, ErrBadSignature},
		{"wrong owner key", member, other.Public().SignPublic, wrapped, ctx, ErrBadSignature},
		{"wrong server", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.ServerID = "srv2" }), ErrBadSignature},
		{"wrong owner user", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.OwnerUserID = "mallory" }), ErrBadSignature},
		{"wrong workspace", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.WorkspaceID = "ws2" }), ErrBadSignature},
		{"wrong member user", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.MemberUserID = "bob" }), ErrBadSignature},
		{"wrong version", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.KeyVersion = 2 }), ErrBadSignature},
		{"field shift", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.ServerID, c.OwnerUserID = "srvo", "wner" }), ErrBadSignature},
		{"short owner key", member, ownerSign[:31], wrapped, ctx, ErrInvalidKeys},
		{"nil owner key", member, nil, wrapped, ctx, ErrInvalidKeys},
		{"truncated", member, ownerSign, wrapped[:len(wrapped)-1], ctx, ErrMalformed},
		{"extended", member, ownerSign, append(append([]byte(nil), wrapped...), 0), ctx, ErrMalformed},
		{"empty", member, ownerSign, nil, ctx, ErrMalformed},
		{"empty context", member, ownerSign, wrapped, WrapContext{}, ErrInvalidContext},
		{"zero version", member, ownerSign, wrapped, withCtx(func(c *WrapContext) { c.KeyVersion = 0 }), ErrInvalidContext},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wk, err := OpenMemberWrap(tt.member, tt.ownerSign, tt.wrapped, tt.ctx)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if wk != nil {
				t.Fatal("returned a key on failure")
			}
		})
	}
}

func TestOpenMemberWrapEveryByteTampered(t *testing.T) {
	owner, member := mustAccountKeys(t), mustAccountKeys(t)
	v1, _ := mustWorkspaceKeys(t)
	ctx := baseWrapContext(1)
	wrapped, err := SealMemberWrap(owner, member.Public(), v1, ctx)
	if err != nil {
		t.Fatalf("SealMemberWrap: %v", err)
	}
	for i := range wrapped {
		tampered := append([]byte(nil), wrapped...)
		tampered[i] ^= 0x01
		wk, err := OpenMemberWrap(member, owner.Public().SignPublic, tampered, ctx)
		if err == nil || wk != nil {
			t.Fatalf("byte %d: tampered wrap opened", i)
		}
		if i == 0 {
			if !errors.Is(err, ErrMalformed) {
				t.Fatalf("byte 0: err = %v, want ErrMalformed", err)
			}
		} else if !errors.Is(err, ErrBadSignature) {
			t.Fatalf("byte %d: err = %v, want ErrBadSignature", i, err)
		}
	}
}

// TestOpenMemberWrapDecryptFailure covers a validly signed wrap whose HPKE
// ciphertext was not sealed to this member: the signature checks out (a
// buggy or malicious owner signed it) but decryption must still fail.
func TestOpenMemberWrapDecryptFailure(t *testing.T) {
	owner, member, other := mustAccountKeys(t), mustAccountKeys(t), mustAccountKeys(t)
	v1, _ := mustWorkspaceKeys(t)
	ctx := baseWrapContext(1)
	sealedToOther, err := SealMemberWrap(owner, other.Public(), v1, ctx)
	if err != nil {
		t.Fatalf("SealMemberWrap: %v", err)
	}
	enc := sealedToOther[1 : 1+wrapEncSize]
	ciphertext := sealedToOther[1+wrapEncSize+wrapSigSize:]
	resigned := resign(t, owner, ctx, member.Public().KEMPublic, enc, ciphertext)
	_, err = OpenMemberWrap(member, owner.Public().SignPublic, resigned, ctx)
	if !errors.Is(err, ErrAuthenticationFailed) || !errors.Is(err, keyring.ErrAuthenticationFailed) {
		t.Fatalf("err = %v, want ErrAuthenticationFailed matching keyring's", err)
	}
}

// TestOpenMemberWrapVersionMismatch covers a signed wrap whose sealed key
// version differs from the context — only a misbehaving owner could produce
// one, and the member must still reject it.
func TestOpenMemberWrapVersionMismatch(t *testing.T) {
	owner, member := mustAccountKeys(t), mustAccountKeys(t)
	_, v2 := mustWorkspaceKeys(t)
	ctx := baseWrapContext(1)
	keyID := v2.KeyID()
	payload := joinLengthPrefixed(keyID[:], uint32Bytes(v2.Version()), v2.Material())
	enc, ciphertext, err := keyring.SealForDevice(member.Public().KEMPublic, payload, wrapInfo(ctx))
	if err != nil {
		t.Fatalf("SealForDevice: %v", err)
	}
	wrapped := resign(t, owner, ctx, member.Public().KEMPublic, enc, ciphertext)
	wk, err := OpenMemberWrap(member, owner.Public().SignPublic, wrapped, ctx)
	if !errors.Is(err, ErrKeyVersionMismatch) || wk != nil {
		t.Fatalf("err = %v, want ErrKeyVersionMismatch", err)
	}
}

// resign assembles a wire-format wrap from HPKE output signed by owner.
func resign(t *testing.T, owner *AccountKeys, ctx WrapContext, memberKEM, enc, ciphertext []byte) []byte {
	t.Helper()
	sig, err := owner.sign(wrapSignedMessage(ctx, memberKEM, enc, ciphertext))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	out := []byte{wrapFormatVersion}
	out = append(out, enc...)
	out = append(out, sig...)
	return append(out, ciphertext...)
}

func TestSealMemberWrapRejects(t *testing.T) {
	owner, member := mustAccountKeys(t), mustAccountKeys(t)
	v1, _ := mustWorkspaceKeys(t)
	destroyedOwner := mustAccountKeys(t)
	destroyedOwner.Destroy()
	destroyedKey, err := keyring.NewWorkspaceKey()
	if err != nil {
		t.Fatal(err)
	}
	destroyedKey.Destroy()
	tests := []struct {
		name   string
		owner  *AccountKeys
		member PublicKeys
		wk     *keyring.WorkspaceKey
		ctx    WrapContext
		want   error
	}{
		{"version mismatch", owner, member.Public(), v1, baseWrapContext(2), ErrKeyVersionMismatch},
		{"zero version", owner, member.Public(), v1, baseWrapContext(0), ErrInvalidContext},
		{"empty member id", owner, member.Public(), v1, WrapContext{ServerID: "s", OwnerUserID: "o", WorkspaceID: "w", KeyVersion: 1}, ErrInvalidContext},
		{"bad member keys", owner, PublicKeys{}, v1, baseWrapContext(1), ErrInvalidKeys},
		{"destroyed owner", destroyedOwner, member.Public(), v1, baseWrapContext(1), ErrInvalidKeys},
		{"nil owner", nil, member.Public(), v1, baseWrapContext(1), ErrInvalidKeys},
		{"destroyed key", owner, member.Public(), destroyedKey, baseWrapContext(1), keyring.ErrInvalidKey},
		{"nil key", owner, member.Public(), nil, baseWrapContext(1), keyring.ErrInvalidKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := SealMemberWrap(tt.owner, tt.member, tt.wk, tt.ctx); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestOpenMemberWrapDestroyedMember(t *testing.T) {
	owner, member := mustAccountKeys(t), mustAccountKeys(t)
	v1, _ := mustWorkspaceKeys(t)
	ctx := baseWrapContext(1)
	wrapped, err := SealMemberWrap(owner, member.Public(), v1, ctx)
	if err != nil {
		t.Fatal(err)
	}
	member.Destroy()
	if _, err := OpenMemberWrap(member, owner.Public().SignPublic, wrapped, ctx); !errors.Is(err, ErrInvalidKeys) {
		t.Fatalf("err = %v, want ErrInvalidKeys", err)
	}
}

func TestWrapContextEncodingIsInjective(t *testing.T) {
	a := WrapContext{ServerID: "ab", OwnerUserID: "c", WorkspaceID: "w", MemberUserID: "m", KeyVersion: 1}
	b := WrapContext{ServerID: "a", OwnerUserID: "bc", WorkspaceID: "w", MemberUserID: "m", KeyVersion: 1}
	if string(a.encode()) == string(b.encode()) {
		t.Fatal("shifting characters between fields produced the same encoding")
	}
}
