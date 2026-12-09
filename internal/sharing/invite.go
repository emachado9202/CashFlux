// SPDX-License-Identifier: MIT

package sharing

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"strings"
)

// Invite token and secret sizes, in random bytes before encoding.
const (
	// InviteTokenBytes is the entropy of an invite token (128 bits). The
	// token is public: the server stores its SHA-256.
	InviteTokenBytes = 16
	// InviteSecretBytes is the entropy of an invite secret (256 bits). It
	// lives only in the URL fragment and keys the invite proofs.
	InviteSecretBytes = 32
	// InviteProofSize is the size in bytes of an OwnerProof or InviteeProof.
	InviteProofSize = sha256.Size
)

// Domain labels for the invite proofs. They are distinct so an owner proof
// can never be replayed as an invitee proof or the reverse.
const (
	ownerProofDomain   = "cfshare/invite-owner-proof/v1"
	inviteeProofDomain = "cfshare/invite-invitee-proof/v1"
)

// inviteEncoding is unpadded URL-safe base64 that rejects non-canonical
// trailing bits, so each token and secret has exactly one spelling.
var inviteEncoding = base64.RawURLEncoding.Strict()

// Encoded lengths of an invite token and secret.
var (
	inviteTokenLen  = base64.RawURLEncoding.EncodedLen(InviteTokenBytes)
	inviteSecretLen = base64.RawURLEncoding.EncodedLen(InviteSecretBytes)
)

// NewInviteSecret returns a fresh invite token (128 bits) and secret
// (256 bits), each as unpadded URL-safe base64.
func NewInviteSecret() (token, secret string) {
	raw := make([]byte, InviteTokenBytes+InviteSecretBytes)
	defer clearBytes(raw)
	// crypto/rand.Read never returns an error; it aborts the program if the
	// system random source fails.
	_, _ = rand.Read(raw)
	return inviteEncoding.EncodeToString(raw[:InviteTokenBytes]), inviteEncoding.EncodeToString(raw[InviteTokenBytes:])
}

// InviteLink builds the link the owner shares:
// "<origin>/join#<token>.<secret>". A trailing slash on origin is dropped.
// The secret sits in the fragment, which browsers never send to a server.
func InviteLink(origin, token, secret string) string {
	return strings.TrimRight(origin, "/") + "/join#" + token + "." + secret
}

// ParseInviteFragment splits the URL fragment of an invite link into its
// token and secret. It accepts the fragment with or without one leading '#'
// (as browsers report location.hash) and nothing else: exactly one '.', and
// each half must be canonical unpadded URL-safe base64 of exactly
// InviteTokenBytes and InviteSecretBytes. Failures match ErrMalformed.
func ParseInviteFragment(fragment string) (token, secret string, err error) {
	fragment = strings.TrimPrefix(fragment, "#")
	if len(fragment) != inviteTokenLen+1+inviteSecretLen {
		return "", "", fmt.Errorf("%w: invite fragment is %d characters", ErrMalformed, len(fragment))
	}
	token, secret, ok := strings.Cut(fragment, ".")
	if !ok || strings.Contains(secret, ".") {
		return "", "", fmt.Errorf("%w: invite fragment must be token.secret", ErrMalformed)
	}
	if err := checkInvitePart(token, InviteTokenBytes); err != nil {
		return "", "", fmt.Errorf("%w: invite token: %v", ErrMalformed, err)
	}
	if err := checkInvitePart(secret, InviteSecretBytes); err != nil {
		return "", "", fmt.Errorf("%w: invite secret: %v", ErrMalformed, err)
	}
	return token, secret, nil
}

// checkInvitePart reports whether s is canonical base64 of exactly want
// bytes.
func checkInvitePart(s string, want int) error {
	raw, err := inviteEncoding.DecodeString(s)
	defer clearBytes(raw)
	if err != nil {
		return fmt.Errorf("not base64: %v", err)
	}
	if len(raw) != want {
		return fmt.Errorf("decodes to %d bytes, want %d", len(raw), want)
	}
	return nil
}

// OwnerProof proves to the invitee that the owner's public keys came from
// the person who created the invite link: HMAC-SHA256 keyed by secret over
//
//	lp("cfshare/invite-owner-proof/v1") ‖ lp(SignPublic) ‖ lp(KEMPublic) ‖
//	lp(ownerUserID) ‖ lp(workspaceID)
func OwnerProof(secret string, ownerPub PublicKeys, ownerUserID, workspaceID string) []byte {
	return inviteMAC(secret, joinLengthPrefixed(
		[]byte(ownerProofDomain),
		ownerPub.SignPublic,
		ownerPub.KEMPublic,
		[]byte(ownerUserID),
		[]byte(workspaceID),
	))
}

// InviteeProof proves to the owner that the invitee's public keys came from
// someone holding the invite link: HMAC-SHA256 keyed by secret over
//
//	lp("cfshare/invite-invitee-proof/v1") ‖ lp(SignPublic) ‖ lp(KEMPublic) ‖
//	lp(token)
func InviteeProof(secret string, inviteePub PublicKeys, token string) []byte {
	return inviteMAC(secret, joinLengthPrefixed(
		[]byte(inviteeProofDomain),
		inviteePub.SignPublic,
		inviteePub.KEMPublic,
		[]byte(token),
	))
}

// VerifyOwnerProof reports, in constant time, whether proof is the
// OwnerProof for these inputs. It rejects an empty secret, malformed public
// keys and a proof of the wrong length.
func VerifyOwnerProof(secret string, ownerPub PublicKeys, ownerUserID, workspaceID string, proof []byte) bool {
	if secret == "" || len(proof) != InviteProofSize || ownerPub.Validate() != nil {
		return false
	}
	return hmac.Equal(proof, OwnerProof(secret, ownerPub, ownerUserID, workspaceID))
}

// VerifyInviteeProof reports, in constant time, whether proof is the
// InviteeProof for these inputs. It rejects an empty secret, malformed
// public keys and a proof of the wrong length.
func VerifyInviteeProof(secret string, inviteePub PublicKeys, token string, proof []byte) bool {
	if secret == "" || len(proof) != InviteProofSize || inviteePub.Validate() != nil {
		return false
	}
	return hmac.Equal(proof, InviteeProof(secret, inviteePub, token))
}

// inviteMAC is HMAC-SHA256 keyed by the invite secret string.
func inviteMAC(secret string, message []byte) []byte {
	key := []byte(secret)
	defer clearBytes(key)
	mac := hmac.New(sha256.New, key)
	mac.Write(message)
	return mac.Sum(nil)
}
