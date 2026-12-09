// SPDX-License-Identifier: MIT

package sharing

import (
	"bytes"
	"errors"
	"regexp"
	"testing"
)

func TestAccountKeysMarshalRoundTrip(t *testing.T) {
	k := mustAccountKeys(t)
	bundle := k.MarshalPrivate()
	if len(bundle) != privateBundleSize {
		t.Fatalf("bundle is %d bytes, want %d", len(bundle), privateBundleSize)
	}
	back, err := UnmarshalAccountKeys(bundle)
	if err != nil {
		t.Fatalf("UnmarshalAccountKeys: %v", err)
	}
	defer back.Destroy()
	if !bytes.Equal(back.Public().SignPublic, k.Public().SignPublic) || !bytes.Equal(back.Public().KEMPublic, k.Public().KEMPublic) {
		t.Fatal("public keys changed across marshal round trip")
	}
	if back.Fingerprint() != k.Fingerprint() {
		t.Fatal("fingerprint changed across marshal round trip")
	}
	if !bytes.Equal(back.MarshalPrivate(), bundle) {
		t.Fatal("re-marshalled bundle differs")
	}
}

func TestUnmarshalAccountKeysRejects(t *testing.T) {
	good := mustAccountKeys(t).MarshalPrivate()
	mutate := func(f func([]byte) []byte) []byte { return f(append([]byte(nil), good...)) }
	tests := []struct {
		name string
		data []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"truncated", good[:len(good)-1]},
		{"header only", good[:5]},
		{"trailing byte", append(append([]byte(nil), good...), 0)},
		{"wrong magic", mutate(func(b []byte) []byte { b[0] = 'X'; return b })},
		{"wrong version", mutate(func(b []byte) []byte { b[4] = 2; return b })},
		{"garbage", bytes.Repeat([]byte{0xff}, privateBundleSize)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := UnmarshalAccountKeys(tt.data); !errors.Is(err, ErrInvalidKeys) {
				t.Fatalf("err = %v, want ErrInvalidKeys", err)
			}
		})
	}
}

func TestAccountKeysPublicAndFingerprint(t *testing.T) {
	a, b := mustAccountKeys(t), mustAccountKeys(t)
	if err := a.Public().Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	fp := a.Fingerprint()
	if !regexp.MustCompile(`^([0-9A-F]{4} ){4}[0-9A-F]{4}$`).MatchString(fp) {
		t.Fatalf("fingerprint %q has the wrong shape", fp)
	}
	if fp == b.Fingerprint() {
		t.Fatal("two accounts share a fingerprint")
	}
	if fp != a.Fingerprint() {
		t.Fatal("fingerprint is not deterministic")
	}
	pub := a.Public()
	pub.SignPublic[0] ^= 1
	if a.Public().SignPublic[0] == pub.SignPublic[0] {
		t.Fatal("Public returned an alias to internal state")
	}
	// Swapping the two keys must change the fingerprint (canonical encoding).
	swapped := PublicKeys{SignPublic: a.Public().KEMPublic, KEMPublic: a.Public().SignPublic}
	if swapped.Fingerprint() == fp {
		t.Fatal("fingerprint ignores which key is which")
	}
}

func TestPublicKeysValidate(t *testing.T) {
	good := mustAccountKeys(t).Public()
	tests := []struct {
		name string
		pub  PublicKeys
	}{
		{"empty", PublicKeys{}},
		{"short sign", PublicKeys{SignPublic: good.SignPublic[:31], KEMPublic: good.KEMPublic}},
		{"short kem", PublicKeys{SignPublic: good.SignPublic, KEMPublic: good.KEMPublic[:31]}},
		{"long kem", PublicKeys{SignPublic: good.SignPublic, KEMPublic: make([]byte, 33)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.pub.Validate(); !errors.Is(err, ErrInvalidKeys) {
				t.Fatalf("err = %v, want ErrInvalidKeys", err)
			}
		})
	}
}

func TestAccountKeysDestroy(t *testing.T) {
	k := mustAccountKeys(t)
	k.Destroy()
	if !k.Destroyed() || k.MarshalPrivate() != nil {
		t.Fatal("destroyed keys still marshal")
	}
	var nilKeys *AccountKeys
	nilKeys.Destroy()
	if !nilKeys.Destroyed() || nilKeys.Public().SignPublic != nil {
		t.Fatal("nil keys misbehave")
	}
}
