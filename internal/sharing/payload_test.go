// SPDX-License-Identifier: MIT

package sharing

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/keyring"
)

func scopeFor(purpose string) PayloadScope {
	return PayloadScope{ServerID: "srv", OwnerUserID: "owner", WorkspaceID: "ws", Purpose: purpose}
}

// lookup returns a key callback that serves the given keys by version.
func lookup(keys ...*keyring.WorkspaceKey) func(uint32) (*keyring.WorkspaceKey, error) {
	return func(version uint32) (*keyring.WorkspaceKey, error) {
		for _, k := range keys {
			if k.Version() == version {
				return k, nil
			}
		}
		return nil, fmt.Errorf("%w: %d", keyring.ErrVersionNotFound, version)
	}
}

func TestPayloadRoundTrip(t *testing.T) {
	v1, _ := mustWorkspaceKeys(t)
	for _, purpose := range []string{PurposeBatch, PurposeSnapshot, PurposeBlob} {
		for _, plain := range [][]byte{nil, {}, []byte("hello"), bytes.Repeat([]byte{0xab}, 70_000)} {
			sealed, err := SealPayload(v1, scopeFor(purpose), plain)
			if err != nil {
				t.Fatalf("%s: SealPayload: %v", purpose, err)
			}
			if !IsSharedEnvelope(sealed) {
				t.Fatalf("%s: envelope lacks marker", purpose)
			}
			got, err := OpenPayload(lookup(v1), scopeFor(purpose), sealed)
			if err != nil {
				t.Fatalf("%s: OpenPayload: %v", purpose, err)
			}
			if !bytes.Equal(got, plain) {
				t.Fatalf("%s: plaintext changed", purpose)
			}
		}
	}
	if v1.Destroyed() {
		t.Fatal("OpenPayload destroyed the caller's key")
	}
}

func TestPayloadRotation(t *testing.T) {
	v1, v2 := mustWorkspaceKeys(t)
	scope := scopeFor(PurposeBatch)
	old, err := SealPayload(v1, scope, []byte("before rotation"))
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := SealPayload(v2, scope, []byte("after rotation"))
	if err != nil {
		t.Fatal(err)
	}
	keys := lookup(v1, v2)
	for _, tc := range []struct {
		sealed []byte
		want   string
	}{{old, "before rotation"}, {fresh, "after rotation"}} {
		got, err := OpenPayload(keys, scope, tc.sealed)
		if err != nil || string(got) != tc.want {
			t.Fatalf("OpenPayload = %q, %v; want %q", got, err, tc.want)
		}
	}
	// A reader that lost v1 cannot open old data, and says why.
	if _, err := OpenPayload(lookup(v2), scope, old); !errors.Is(err, keyring.ErrVersionNotFound) {
		t.Fatalf("err = %v, want the lookup's ErrVersionNotFound", err)
	}
}

func TestPayloadKeyLookupMismatch(t *testing.T) {
	v1, v2 := mustWorkspaceKeys(t)
	scope := scopeFor(PurposeSnapshot)
	sealed, err := SealPayload(v1, scope, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	impostor, err := keyring.NewWorkspaceKeyFromMaterial(keyring.KeyID{1}, 1, v1.Material())
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		keys func(uint32) (*keyring.WorkspaceKey, error)
		want error
	}{
		{"wrong version returned", func(uint32) (*keyring.WorkspaceKey, error) { return v2, nil }, ErrKeyVersionMismatch},
		{"wrong key id returned", func(uint32) (*keyring.WorkspaceKey, error) { return impostor, nil }, ErrKeyVersionMismatch},
		{"nil key returned", func(uint32) (*keyring.WorkspaceKey, error) { return nil, nil }, keyring.ErrInvalidKey},
		{"nil lookup", nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := OpenPayload(tt.keys, scope, sealed)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestPayloadScopeMismatch(t *testing.T) {
	v1, _ := mustWorkspaceKeys(t)
	base := scopeFor(PurposeBatch)
	sealed, err := SealPayload(v1, base, []byte("secret batch"))
	if err != nil {
		t.Fatal(err)
	}
	with := func(f func(*PayloadScope)) PayloadScope { s := base; f(&s); return s }
	tests := []struct {
		name  string
		scope PayloadScope
	}{
		{"other server", with(func(s *PayloadScope) { s.ServerID = "srv2" })},
		{"other owner", with(func(s *PayloadScope) { s.OwnerUserID = "mallory" })},
		{"other workspace", with(func(s *PayloadScope) { s.WorkspaceID = "ws2" })},
		{"other purpose", with(func(s *PayloadScope) { s.Purpose = PurposeSnapshot })},
		{"field shift", with(func(s *PayloadScope) { s.ServerID, s.OwnerUserID = "srvo", "wner" })},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := OpenPayload(lookup(v1), tt.scope, sealed)
			if !errors.Is(err, ErrAuthenticationFailed) || !errors.Is(err, keyring.ErrAuthenticationFailed) {
				t.Fatalf("err = %v, want ErrAuthenticationFailed", err)
			}
		})
	}
}

func TestPayloadEveryByteTampered(t *testing.T) {
	v1, _ := mustWorkspaceKeys(t)
	for _, purpose := range []string{PurposeBatch, PurposeBlob} {
		scope := scopeFor(purpose)
		sealed, err := SealPayload(v1, scope, []byte("tamper me"))
		if err != nil {
			t.Fatal(err)
		}
		for i := range sealed {
			tampered := append([]byte(nil), sealed...)
			tampered[i] ^= 0x01
			if _, err := OpenPayload(lookup(v1), scope, tampered); err == nil {
				t.Fatalf("%s byte %d: tampered envelope opened", purpose, i)
			}
		}
	}
}

func TestOpenPayloadMalformed(t *testing.T) {
	v1, _ := mustWorkspaceKeys(t)
	scope := scopeFor(PurposeBatch)
	sealed, err := SealPayload(v1, scope, []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	zeroVersion := append([]byte(nil), sealed...)
	copy(zeroVersion[len(EnvelopeMarker)+1:], []byte{0, 0, 0, 0})
	badFormat := append([]byte(nil), sealed...)
	badFormat[len(EnvelopeMarker)] = 2
	tests := []struct {
		name   string
		sealed []byte
	}{
		{"nil", nil},
		{"marker only", []byte(EnvelopeMarker)},
		{"cf1 envelope", cryptobox.Marshal(cryptobox.Envelope{V: 1, Alg: cryptobox.AlgAESGCM, Salt: "a", IV: "b", Cipher: "c"})},
		{"plain JSON", []byte(`{"accounts":[]}`)},
		{"too short", sealed[:minEnvelopeSize-1]},
		{"zero version", zeroVersion},
		{"unknown format", badFormat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := OpenPayload(lookup(v1), scope, tt.sealed); !errors.Is(err, ErrMalformed) {
				t.Fatalf("err = %v, want ErrMalformed", err)
			}
		})
	}
}

func TestPayloadInvalidScope(t *testing.T) {
	v1, _ := mustWorkspaceKeys(t)
	for _, scope := range []PayloadScope{
		{},
		{ServerID: "s", OwnerUserID: "o", WorkspaceID: "w", Purpose: "notes"},
		{ServerID: "s", OwnerUserID: "o", Purpose: PurposeBlob},
		{ServerID: "s", WorkspaceID: "w", Purpose: PurposeBlob},
		{OwnerUserID: "o", WorkspaceID: "w", Purpose: PurposeBlob},
	} {
		if _, err := SealPayload(v1, scope, []byte("x")); !errors.Is(err, ErrInvalidContext) {
			t.Fatalf("SealPayload(%+v) err = %v, want ErrInvalidContext", scope, err)
		}
		if _, err := OpenPayload(lookup(v1), scope, []byte(EnvelopeMarker)); !errors.Is(err, ErrInvalidContext) {
			t.Fatalf("OpenPayload(%+v) err = %v, want ErrInvalidContext", scope, err)
		}
	}
	destroyed, err := keyring.NewWorkspaceKey()
	if err != nil {
		t.Fatal(err)
	}
	destroyed.Destroy()
	if _, err := SealPayload(destroyed, scopeFor(PurposeBatch), []byte("x")); !errors.Is(err, keyring.ErrInvalidKey) {
		t.Fatalf("destroyed key: err = %v, want keyring.ErrInvalidKey", err)
	}
}

func TestBlobDeterminism(t *testing.T) {
	v1, v2 := mustWorkspaceKeys(t)
	other, _ := mustWorkspaceKeys(t)
	scope := scopeFor(PurposeBlob)
	content := []byte("receipt.jpg bytes")
	seal := func(wk *keyring.WorkspaceKey, s PayloadScope, plain []byte) []byte {
		t.Helper()
		out, err := SealPayload(wk, s, plain)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	a, b := seal(v1, scope, content), seal(v1, scope, content)
	if !bytes.Equal(a, b) {
		t.Fatal("same blob in the same workspace and version sealed differently")
	}
	otherWorkspace := scope
	otherWorkspace.WorkspaceID = "ws2"
	cases := map[string][]byte{
		"different content":       seal(v1, scope, []byte("other bytes")),
		"different workspace key": seal(other, scope, content),
		"different key version":   seal(v2, scope, content),
		"same key, other scope":   seal(v1, otherWorkspace, content),
	}
	for name, sealed := range cases {
		if bytes.Equal(sealed[envelopeHeaderSize:envelopeHeaderSize+keyring.NonceSize], a[envelopeHeaderSize:envelopeHeaderSize+keyring.NonceSize]) {
			t.Fatalf("%s: nonce repeated", name)
		}
		if bytes.Equal(sealed, a) {
			t.Fatalf("%s: envelope repeated", name)
		}
	}
	batch := scopeFor(PurposeBatch)
	if bytes.Equal(seal(v1, batch, content), seal(v1, batch, content)) {
		t.Fatal("batch sealing is deterministic; it must use a random nonce")
	}
}

// TestBlobNonceMustMatchContent rejects a blob that authenticates but whose
// nonce was not derived from its content, so dedupe stays trustworthy.
func TestBlobNonceMustMatchContent(t *testing.T) {
	v1, _ := mustWorkspaceKeys(t)
	scope := scopeFor(PurposeBlob)
	header := envelopeHeader(v1.Version(), v1.KeyID())
	aead, err := payloadAEAD(v1, PurposeBlob)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, keyring.NonceSize)
	sealed := aead.Seal(append(append([]byte(nil), header...), nonce...), nonce, []byte("x"), payloadAAD(scope, header))
	if _, err := OpenPayload(lookup(v1), scope, sealed); !errors.Is(err, ErrAuthenticationFailed) {
		t.Fatalf("err = %v, want ErrAuthenticationFailed", err)
	}
}

func TestIsSharedEnvelope(t *testing.T) {
	tests := []struct {
		data []byte
		want bool
	}{
		{nil, false},
		{[]byte("\x00cf2"), false},
		{[]byte(EnvelopeMarker), true},
		{[]byte(cryptobox.EnvelopeMarker + "{}"), false},
		{[]byte(`{"v":1}`), false},
	}
	for _, tt := range tests {
		if got := IsSharedEnvelope(tt.data); got != tt.want {
			t.Fatalf("IsSharedEnvelope(%q) = %v, want %v", tt.data, got, tt.want)
		}
		if tt.want && cryptobox.IsEnvelope(tt.data) {
			t.Fatalf("%q is detected as both envelope kinds", tt.data)
		}
	}
}
