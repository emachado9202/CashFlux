// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// TokenHash is the server's identifier for an invite: lowercase hex SHA-256
// of the trimmed token.
func TokenHash(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// PendingInvite is an invite this owner device created and has not yet
// completed. The secret must stay on this device, encrypted at rest, until
// the invitee is approved: it is what proves the invitee's keys.
type PendingInvite struct {
	TokenHash   string    `json:"tokenHash"`
	Token       string    `json:"token"`
	Secret      string    `json:"secret"`
	WorkspaceID string    `json:"workspaceId"`
	Link        string    `json:"link"`
	CreatedAt   time.Time `json:"createdAt"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// Expired reports whether the invite has expired at now.
func (p PendingInvite) Expired(now time.Time) bool {
	return !p.ExpiresAt.IsZero() && !now.Before(p.ExpiresAt)
}

// InviteStore keeps pending invites on the owner's device.
type InviteStore interface {
	PutInvite(p PendingInvite) error
	Invite(tokenHash string) (PendingInvite, bool)
	DeleteInvite(tokenHash string) error
}

// CreateInvite creates an invite link to the owner's workspace. The invite
// (with its secret) is saved locally before the server learns about it, so a
// crash can never leave a server invite whose secret is lost. link builds
// the address the invitee opens from the token and secret (see JoinLink).
func CreateInvite(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding, link func(token, secret string) string, store InviteStore, now time.Time) (PendingInvite, error) {
	if !b.IsOwner() {
		return PendingInvite{}, fmt.Errorf("%w: only the owner can invite", ErrInvalidBinding)
	}
	if err := b.Validate(); err != nil {
		return PendingInvite{}, err
	}
	token, secret := sharing.NewInviteSecret()
	p := PendingInvite{
		TokenHash:   TokenHash(token),
		Token:       token,
		Secret:      secret,
		WorkspaceID: b.WorkspaceID,
		Link:        link(token, secret),
		CreatedAt:   now.UTC(),
		ExpiresAt:   now.UTC().Add(7 * 24 * time.Hour),
	}
	if err := store.PutInvite(p); err != nil {
		return PendingInvite{}, fmt.Errorf("sharedws: save invite: %w", err)
	}
	resp, err := rpc.CreateInvite(ctx, backendrpc.CreateInviteRequest{
		Workspace:  b.WorkspaceID,
		Token:      token,
		OwnerProof: sharing.OwnerProof(secret, self.Public(), b.OwnerUserID, b.WorkspaceID),
	})
	if err != nil {
		_ = store.DeleteInvite(p.TokenHash)
		return PendingInvite{}, fmt.Errorf("sharedws: create invite: %w", err)
	}
	if t, perr := time.Parse(time.RFC3339, resp.ExpiresAt); perr == nil {
		p.ExpiresAt = t.UTC()
		if err := store.PutInvite(p); err != nil {
			return PendingInvite{}, fmt.Errorf("sharedws: save invite: %w", err)
		}
	}
	return p, nil
}

// JoinLink is the invite link "<appOrigin>/join#token.secret". When the app
// is not served by the sync server itself, the server address is added as a
// "server" query parameter so a fresh browser knows where to connect. The
// secret stays in the fragment, which browsers never send anywhere.
func JoinLink(appOrigin, serverURL, token, secret string) string {
	link := sharing.InviteLink(appOrigin, token, secret)
	appOrigin = strings.TrimRight(appOrigin, "/")
	serverURL = strings.TrimRight(strings.TrimSpace(serverURL), "/")
	if serverURL == "" || strings.EqualFold(serverURL, appOrigin) {
		return link
	}
	return strings.Replace(link, "/join#", "/join?server="+url.QueryEscape(serverURL)+"#", 1)
}

// JoinServer returns the server address carried by a join link's query, or
// "" when the link names none (the app's own server is meant).
func JoinServer(rawQuery string) string {
	q, err := url.ParseQuery(strings.TrimPrefix(rawQuery, "?"))
	if err != nil {
		return ""
	}
	server := strings.TrimSpace(q.Get("server"))
	u, err := url.Parse(server)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ""
	}
	return strings.TrimRight(server, "/")
}

// Approval reports one accepted invite the owner device processed.
type Approval struct {
	TokenHash   string
	MemberID    string
	Username    string
	Fingerprint string
	// Rejected is set when the invitee's keys failed the proof check; no
	// key was sent. Unknown is set when this device does not hold the
	// invite's secret (it was created on another device).
	Rejected bool
	Unknown  bool
	Keys     sharing.PublicKeys
}

// MemberPins records the public keys an owner verified for each member.
type MemberPins interface {
	PinMember(memberID string, keys sharing.PublicKeys) error
}

// ApprovePending completes every accepted invite whose secret this device
// holds: it verifies the invitee's keys against the secret, wraps every key
// version in chain for them, stores the wraps and marks the invite completed
// in one request, then forgets the secret and pins the member's keys.
func ApprovePending(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding, chain *KeyChain, store InviteStore, pins MemberPins) ([]Approval, error) {
	if !b.IsOwner() {
		return nil, fmt.Errorf("%w: only the owner approves members", ErrInvalidBinding)
	}
	if chain.Len() == 0 {
		return nil, ErrNotShared
	}
	resp, err := rpc.ListPendingAcceptances(ctx, backendrpc.ListPendingAcceptancesRequest{Workspace: b.WorkspaceID})
	if err != nil {
		return nil, fmt.Errorf("sharedws: list accepted invites: %w", err)
	}
	var out []Approval
	for _, item := range resp.Items {
		keys := sharing.PublicKeys{SignPublic: item.InviteeSignPublic, KEMPublic: item.InviteeKEMPublic}
		a := Approval{TokenHash: item.TokenHash, MemberID: item.MemberUserID, Username: item.MemberUsername, Keys: keys}
		if keys.Validate() == nil {
			a.Fingerprint = keys.Fingerprint()
		}
		invite, ok := store.Invite(strings.ToLower(item.TokenHash))
		if !ok {
			a.Unknown = true
			out = append(out, a)
			continue
		}
		if !sharing.VerifyInviteeProof(invite.Secret, keys, invite.Token, item.InviteeProof) {
			a.Rejected = true
			out = append(out, a)
			continue
		}
		wraps := make([]backendrpc.KeyWrap, 0, chain.Len())
		for _, v := range chain.Versions() {
			wk, err := chain.Lookup(v)
			if err != nil {
				return out, err
			}
			w, err := sharing.SealMemberWrap(self, keys, wk, b.WrapContext(item.MemberUserID, v))
			if err != nil {
				return out, fmt.Errorf("sharedws: wrap key for %s: %w", item.MemberUsername, err)
			}
			wraps = append(wraps, backendrpc.KeyWrap{MemberUserID: item.MemberUserID, KeyVersion: int64(v), Wrapped: w})
		}
		if _, err := rpc.PutKeyWraps(ctx, backendrpc.PutKeyWrapsRequest{Workspace: b.WorkspaceID, Wraps: wraps, CompleteTokenHash: invite.TokenHash}); err != nil {
			return out, fmt.Errorf("sharedws: send key to %s: %w", item.MemberUsername, err)
		}
		if pins != nil {
			if err := pins.PinMember(item.MemberUserID, keys); err != nil {
				return out, fmt.Errorf("sharedws: remember keys for %s: %w", item.MemberUsername, err)
			}
		}
		if err := store.DeleteInvite(invite.TokenHash); err != nil {
			return out, fmt.Errorf("sharedws: forget completed invite: %w", err)
		}
		out = append(out, a)
	}
	return out, nil
}

// RevokeInvite revokes a pending invite on the server and forgets it here.
func RevokeInvite(ctx context.Context, rpc RPC, b Binding, tokenHash string, store InviteStore) error {
	if _, err := rpc.RevokeInvite(ctx, backendrpc.RevokeInviteRequest{Workspace: b.WorkspaceID, TokenHash: tokenHash}); err != nil {
		return fmt.Errorf("sharedws: revoke invite: %w", err)
	}
	return store.DeleteInvite(tokenHash)
}

// InvitePreview is a verified description of an invite for the invitee.
type InvitePreview struct {
	OwnerUserID   string
	OwnerUsername string
	WorkspaceID   string
	OwnerKeys     sharing.PublicKeys
	ExpiresAt     string
	Status        string
}

// PreviewInvite looks up an invite and verifies the owner's keys against the
// link secret. Only a verified preview may be pinned.
func PreviewInvite(ctx context.Context, rpc RPC, token, secret string) (InvitePreview, error) {
	resp, err := rpc.GetInvite(ctx, backendrpc.GetInviteRequest{Token: token})
	if err != nil {
		return InvitePreview{}, fmt.Errorf("sharedws: look up invite: %w", err)
	}
	p := InvitePreview{
		OwnerUserID:   resp.OwnerUserID,
		OwnerUsername: resp.OwnerUsername,
		WorkspaceID:   resp.Workspace,
		OwnerKeys:     sharing.PublicKeys{SignPublic: resp.OwnerSignPublic, KEMPublic: resp.OwnerKEMPublic},
		ExpiresAt:     resp.ExpiresAt,
		Status:        resp.Status,
	}
	if !sharing.VerifyOwnerProof(secret, p.OwnerKeys, p.OwnerUserID, p.WorkspaceID, resp.OwnerProof) {
		return InvitePreview{}, ErrOwnerProofInvalid
	}
	switch p.Status {
	case backendrpc.InviteStatusExpired, backendrpc.InviteStatusRevoked:
		return p, ErrInviteUnavailable
	}
	return p, nil
}

// AcceptInvite proves this account's keys to the owner with the link secret
// and records the acceptance.
func AcceptInvite(ctx context.Context, rpc RPC, self *sharing.AccountKeys, token, secret string) (backendrpc.AcceptInviteResponse, error) {
	pub := self.Public()
	resp, err := rpc.AcceptInvite(ctx, backendrpc.AcceptInviteRequest{
		Token:             token,
		InviteeSignPublic: pub.SignPublic,
		InviteeKEMPublic:  pub.KEMPublic,
		InviteeProof:      sharing.InviteeProof(secret, pub, token),
	})
	if err != nil {
		return backendrpc.AcceptInviteResponse{}, fmt.Errorf("sharedws: accept invite: %w", err)
	}
	return resp, nil
}
