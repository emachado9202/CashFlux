// SPDX-License-Identifier: MIT

package sharing

import (
	"bytes"
	"testing"

	"github.com/monstercameron/CashFlux/internal/keyring"
)

func FuzzParseInviteFragment(f *testing.F) {
	token, secret := NewInviteSecret()
	f.Add(token + "." + secret)
	f.Add("#" + token + "." + secret)
	f.Add("")
	f.Add("a.b")
	f.Fuzz(func(t *testing.T, fragment string) {
		gotToken, gotSecret, err := ParseInviteFragment(fragment)
		if err != nil {
			return
		}
		// Anything accepted must re-serialise to the same fragment.
		if gotToken+"."+gotSecret != fragment && "#"+gotToken+"."+gotSecret != fragment {
			t.Fatalf("accepted %q but it does not round-trip", fragment)
		}
	})
}

func FuzzUnmarshalAccountKeys(f *testing.F) {
	k, err := GenerateAccountKeys()
	if err != nil {
		f.Fatal(err)
	}
	f.Add(k.MarshalPrivate())
	f.Add([]byte{})
	f.Add([]byte("CFAK\x01"))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := UnmarshalAccountKeys(data)
		if err != nil {
			return
		}
		defer got.Destroy()
		if !bytes.Equal(got.MarshalPrivate(), data) {
			t.Fatal("accepted bundle does not round-trip")
		}
	})
}

func FuzzOpenMemberWrap(f *testing.F) {
	owner, err := GenerateAccountKeys()
	if err != nil {
		f.Fatal(err)
	}
	member, err := GenerateAccountKeys()
	if err != nil {
		f.Fatal(err)
	}
	wk, err := keyring.NewWorkspaceKey()
	if err != nil {
		f.Fatal(err)
	}
	ctx := baseWrapContext(1)
	wrapped, err := SealMemberWrap(owner, member.Public(), wk, ctx)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(wrapped)
	f.Add([]byte{})
	f.Add(make([]byte, MemberWrapSize))
	f.Fuzz(func(t *testing.T, data []byte) {
		got, err := OpenMemberWrap(member, owner.Public().SignPublic, data, ctx)
		if err != nil {
			return
		}
		defer got.Destroy()
		if !bytes.Equal(data, wrapped) {
			t.Fatal("a wrap the owner never signed was accepted")
		}
	})
}

func FuzzOpenPayload(f *testing.F) {
	wk, err := keyring.NewWorkspaceKey()
	if err != nil {
		f.Fatal(err)
	}
	scope := scopeFor(PurposeBlob)
	sealed, err := SealPayload(wk, scope, []byte("seed"))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(sealed)
	f.Add([]byte(EnvelopeMarker))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		plain, err := OpenPayload(lookup(wk), scope, data)
		if err != nil {
			return
		}
		if !bytes.Equal(data, sealed) || string(plain) != "seed" {
			t.Fatal("a forged envelope was accepted")
		}
	})
}
