// SPDX-License-Identifier: MIT

package sharing

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestNewInviteSecret(t *testing.T) {
	token, secret := NewInviteSecret()
	rawToken, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(rawToken) != InviteTokenBytes {
		t.Fatalf("token %q: %d bytes, err %v", token, len(rawToken), err)
	}
	rawSecret, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(rawSecret) != InviteSecretBytes {
		t.Fatalf("secret %q: %d bytes, err %v", secret, len(rawSecret), err)
	}
	token2, secret2 := NewInviteSecret()
	if token == token2 || secret == secret2 || token == secret {
		t.Fatal("invite values repeat")
	}
}

func TestInviteLinkRoundTrip(t *testing.T) {
	token, secret := NewInviteSecret()
	for _, origin := range []string{"https://cash.example", "https://cash.example/"} {
		link := InviteLink(origin, token, secret)
		want := "https://cash.example/join#" + token + "." + secret
		if link != want {
			t.Fatalf("InviteLink(%q) = %q, want %q", origin, link, want)
		}
		_, fragment, _ := strings.Cut(link, "#")
		for _, f := range []string{fragment, "#" + fragment} {
			gotToken, gotSecret, err := ParseInviteFragment(f)
			if err != nil {
				t.Fatalf("ParseInviteFragment(%q): %v", f, err)
			}
			if gotToken != token || gotSecret != secret {
				t.Fatal("parsed values differ from the originals")
			}
		}
	}
}

func TestParseInviteFragmentRejects(t *testing.T) {
	token, secret := NewInviteSecret()
	stdSecret := strings.NewReplacer("-", "+", "_", "/").Replace(secret)
	if stdSecret == secret {
		// Force a URL-unsafe character so the test is meaningful.
		stdSecret = "+" + secret[1:]
	}
	// A canonical token's last character carries 2 unused bits; flipping
	// them gives a non-canonical spelling of the same bytes.
	nonCanonicalToken := token[:len(token)-1] + string(nonCanonical(token[len(token)-1]))
	tests := []struct {
		name     string
		fragment string
	}{
		{"empty", ""},
		{"hash only", "#"},
		{"missing dot", token + secret},
		{"missing dot same length", token + "x" + secret},
		{"two dots", token + "." + secret[:len(secret)-1] + "."},
		{"extra part", token + "." + secret + ".x"},
		{"double hash", "##" + token + "." + secret},
		{"swapped halves", secret + "." + token},
		{"empty token", "." + secret},
		{"empty secret", token + "."},
		{"bad base64 token", strings.Repeat("!", len(token)) + "." + secret},
		{"standard alphabet", token + "." + stdSecret},
		{"padded", token + "==." + secret[:len(secret)-2]},
		{"non-canonical bits", nonCanonicalToken + "." + secret},
		{"whitespace", " " + token + "." + secret[1:]},
		{"leading slash query", "?" + token[1:] + "." + secret},
		{"too long", token + "." + secret + "A"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if gotT, gotS, err := ParseInviteFragment(tt.fragment); !errors.Is(err, ErrMalformed) || gotT != "" || gotS != "" {
				t.Fatalf("ParseInviteFragment(%q) = %q, %q, %v; want ErrMalformed", tt.fragment, gotT, gotS, err)
			}
		})
	}
}

// nonCanonical returns a base64url character that decodes to the same high
// bits as c but sets the low unused bits, making the encoding non-canonical.
func nonCanonical(c byte) byte {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	i := strings.IndexByte(alphabet, c)
	return alphabet[i|1]
}

func TestInviteProofs(t *testing.T) {
	token, secret := NewInviteSecret()
	_, otherSecret := NewInviteSecret()
	owner, invitee, mallory := mustAccountKeys(t).Public(), mustAccountKeys(t).Public(), mustAccountKeys(t).Public()

	ownerProof := OwnerProof(secret, owner, "owner", "ws")
	if len(ownerProof) != InviteProofSize {
		t.Fatalf("owner proof is %d bytes", len(ownerProof))
	}
	if !VerifyOwnerProof(secret, owner, "owner", "ws", ownerProof) {
		t.Fatal("valid owner proof rejected")
	}
	inviteeProof := InviteeProof(secret, invitee, token)
	if !VerifyInviteeProof(secret, invitee, token, inviteeProof) {
		t.Fatal("valid invitee proof rejected")
	}

	swappedKeys := PublicKeys{SignPublic: owner.SignPublic, KEMPublic: mallory.KEMPublic}
	ownerCases := []struct {
		name        string
		secret      string
		pub         PublicKeys
		user, space string
		proof       []byte
	}{
		{"wrong secret", otherSecret, owner, "owner", "ws", ownerProof},
		{"empty secret", "", owner, "owner", "ws", OwnerProof("", owner, "owner", "ws")},
		{"server-swapped keys", secret, mallory, "owner", "ws", ownerProof},
		{"swapped KEM key only", secret, swappedKeys, "owner", "ws", ownerProof},
		{"wrong owner", secret, owner, "mallory", "ws", ownerProof},
		{"wrong workspace", secret, owner, "owner", "ws2", ownerProof},
		{"field shift", secret, owner, "ownerw", "s", ownerProof},
		{"truncated proof", secret, owner, "owner", "ws", ownerProof[:31]},
		{"nil proof", secret, owner, "owner", "ws", nil},
		{"invalid keys", secret, PublicKeys{}, "owner", "ws", OwnerProof(secret, PublicKeys{}, "owner", "ws")},
		{"tampered proof", secret, owner, "owner", "ws", flip(ownerProof, 7)},
	}
	for _, tt := range ownerCases {
		t.Run("owner/"+tt.name, func(t *testing.T) {
			if VerifyOwnerProof(tt.secret, tt.pub, tt.user, tt.space, tt.proof) {
				t.Fatal("bad owner proof accepted")
			}
		})
	}

	inviteeCases := []struct {
		name   string
		secret string
		pub    PublicKeys
		token  string
		proof  []byte
	}{
		{"wrong secret", otherSecret, invitee, token, inviteeProof},
		{"empty secret", "", invitee, token, InviteeProof("", invitee, token)},
		{"server-swapped keys", secret, mallory, token, inviteeProof},
		{"wrong token", secret, invitee, token + "x", inviteeProof},
		{"truncated proof", secret, invitee, token, inviteeProof[:31]},
		{"tampered proof", secret, invitee, token, flip(inviteeProof, 0)},
	}
	for _, tt := range inviteeCases {
		t.Run("invitee/"+tt.name, func(t *testing.T) {
			if VerifyInviteeProof(tt.secret, tt.pub, tt.token, tt.proof) {
				t.Fatal("bad invitee proof accepted")
			}
		})
	}

	t.Run("cross-domain replay", func(t *testing.T) {
		// The same keys under both proofs must not collide, so a proof of
		// one kind is never accepted as the other.
		asInvitee := InviteeProof(secret, owner, "")
		if VerifyOwnerProof(secret, owner, "", "", asInvitee) {
			t.Fatal("invitee proof accepted as owner proof")
		}
		asOwner := OwnerProof(secret, invitee, "", "")
		if VerifyInviteeProof(secret, invitee, "", asOwner) {
			t.Fatal("owner proof accepted as invitee proof")
		}
	})
}

// flip returns a copy of b with byte i inverted.
func flip(b []byte, i int) []byte {
	out := append([]byte(nil), b...)
	out[i] ^= 0xff
	return out
}
