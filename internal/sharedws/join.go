// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// PendingJoin is an invitation this device is in the middle of accepting.
// It survives the reloads that signing in and setting a passcode cause, so
// the caller keeps it encrypted at rest. The secret never leaves the device.
type PendingJoin struct {
	Token         string `json:"token"`
	Secret        string `json:"secret"`
	ServerURL     string `json:"serverUrl,omitempty"`
	OwnerUserID   string `json:"ownerUserId,omitempty"`
	OwnerUsername string `json:"ownerUsername,omitempty"`
	WorkspaceID   string `json:"workspaceId,omitempty"`
	OwnerSign     []byte `json:"ownerSign,omitempty"`
	OwnerKEM      []byte `json:"ownerKem,omitempty"`
	Verified      bool   `json:"verified,omitempty"`
	Accepted      bool   `json:"accepted,omitempty"`
	AcceptedBy    string `json:"acceptedBy,omitempty"`
	// ServerConfirmed records that the person agreed to switch this browser
	// to the invite's server, away from the one it was connected to.
	ServerConfirmed bool      `json:"serverConfirmed,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
}

// ApplyPreview records a verified preview, pinning the owner's keys.
func (p *PendingJoin) ApplyPreview(v InvitePreview) {
	p.OwnerUserID = v.OwnerUserID
	p.OwnerUsername = v.OwnerUsername
	p.WorkspaceID = v.WorkspaceID
	p.OwnerSign = append([]byte(nil), v.OwnerKeys.SignPublic...)
	p.OwnerKEM = append([]byte(nil), v.OwnerKeys.KEMPublic...)
	p.Verified = true
}

// OwnerFingerprint is the short display form of the pinned owner keys.
func (p PendingJoin) OwnerFingerprint() string {
	keys := sharing.PublicKeys{SignPublic: p.OwnerSign, KEMPublic: p.OwnerKEM}
	if keys.Validate() != nil {
		return ""
	}
	return keys.Fingerprint()
}

// Binding returns the member binding for the joined workspace.
func (p PendingJoin) Binding(serverID, selfUserID, localID string) Binding {
	return Binding{
		ServerID:      serverID,
		OwnerUserID:   p.OwnerUserID,
		OwnerUsername: p.OwnerUsername,
		WorkspaceID:   p.WorkspaceID,
		SelfUserID:    selfUserID,
		LocalID:       localID,
		OwnerSign:     append([]byte(nil), p.OwnerSign...),
	}
}

// IsMember reports whether the signed-in account already belongs to the
// owner's workspace.
func IsMember(ctx context.Context, rpc RPC, ownerUserID, workspaceID string) (backendrpc.SharedWorkspace, bool, error) {
	resp, err := rpc.ListSharedWorkspaces(ctx, backendrpc.ListSharedWorkspacesRequest{})
	if err != nil {
		return backendrpc.SharedWorkspace{}, false, fmt.Errorf("sharedws: list shared workspaces: %w", err)
	}
	for _, w := range resp.Items {
		if w.OwnerUserID == ownerUserID && w.Workspace == workspaceID {
			return w, true, nil
		}
	}
	return backendrpc.SharedWorkspace{}, false, nil
}

// AcceptOrResume accepts the pending join for self, or recognises that an
// earlier attempt already did (the server treats invites as single use, so a
// retry after a lost reply must not fail the join).
func AcceptOrResume(ctx context.Context, rpc RPC, self *sharing.AccountKeys, selfUserID string, p *PendingJoin) error {
	if !p.Verified {
		return ErrOwnerProofInvalid
	}
	if p.OwnerUserID == selfUserID {
		return fmt.Errorf("%w: this is your own workspace", ErrInviteUnavailable)
	}
	if p.Accepted && p.AcceptedBy == selfUserID {
		return nil
	}
	if _, member, err := IsMember(ctx, rpc, p.OwnerUserID, p.WorkspaceID); err != nil {
		return err
	} else if member {
		p.Accepted, p.AcceptedBy = true, selfUserID
		return nil
	}
	resp, err := AcceptInvite(ctx, rpc, self, p.Token, p.Secret)
	if err != nil {
		if _, member, lerr := IsMember(ctx, rpc, p.OwnerUserID, p.WorkspaceID); lerr == nil && member {
			p.Accepted, p.AcceptedBy = true, selfUserID
			return nil
		}
		return err
	}
	if resp.OwnerUserID != p.OwnerUserID || resp.Workspace != p.WorkspaceID {
		return fmt.Errorf("%w: the server joined a different workspace than the link names", ErrOwnerProofInvalid)
	}
	p.Accepted, p.AcceptedBy = true, selfUserID
	return nil
}

// OpenMemberKeys loads a member's key chain, reporting ErrAwaitingApproval
// while the owner has not yet sent any key.
func OpenMemberKeys(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding) (*KeyChain, error) {
	chain, err := LoadKeyChain(ctx, rpc, self, b)
	if err != nil {
		return nil, err
	}
	if chain.Len() == 0 {
		return nil, ErrAwaitingApproval
	}
	return chain, nil
}

// IsAwaiting reports whether err means only that approval is pending.
func IsAwaiting(err error) bool { return errors.Is(err, ErrAwaitingApproval) }
