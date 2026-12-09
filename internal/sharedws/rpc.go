// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"errors"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
)

// RPC is the cashflux.v2.Sharing surface the client uses. The wasm layer
// implements it over the services worker; tests use an in-memory fake.
type RPC interface {
	PutAccountKeys(ctx context.Context, req backendrpc.PutAccountKeysRequest) (backendrpc.PutAccountKeysResponse, error)
	GetAccountKeys(ctx context.Context, req backendrpc.GetAccountKeysRequest) (backendrpc.GetAccountKeysResponse, error)
	CreateInvite(ctx context.Context, req backendrpc.CreateInviteRequest) (backendrpc.CreateInviteResponse, error)
	GetInvite(ctx context.Context, req backendrpc.GetInviteRequest) (backendrpc.GetInviteResponse, error)
	AcceptInvite(ctx context.Context, req backendrpc.AcceptInviteRequest) (backendrpc.AcceptInviteResponse, error)
	ListPendingAcceptances(ctx context.Context, req backendrpc.ListPendingAcceptancesRequest) (backendrpc.ListPendingAcceptancesResponse, error)
	PutKeyWraps(ctx context.Context, req backendrpc.PutKeyWrapsRequest) (backendrpc.PutKeyWrapsResponse, error)
	GetMyKeyWraps(ctx context.Context, req backendrpc.GetMyKeyWrapsRequest) (backendrpc.GetMyKeyWrapsResponse, error)
	ListMembers(ctx context.Context, req backendrpc.ListMembersRequest) (backendrpc.ListMembersResponse, error)
	RemoveMember(ctx context.Context, req backendrpc.RemoveMemberRequest) (backendrpc.RemoveMemberResponse, error)
	RevokeInvite(ctx context.Context, req backendrpc.RevokeInviteRequest) (backendrpc.RevokeInviteResponse, error)
	ListSharedWorkspaces(ctx context.Context, req backendrpc.ListSharedWorkspacesRequest) (backendrpc.ListSharedWorkspacesResponse, error)
}

// Sealer encrypts and decrypts bytes under the account's App Lock passcode
// (the existing cf1 cryptobox). Open must fail on a wrong passcode.
type Sealer interface {
	Seal(plain []byte) ([]byte, error)
	Open(sealed []byte) ([]byte, error)
}

// Errors reported by the orchestration. Each is matched with errors.Is.
var (
	// ErrBundleUnreadable means the server holds account keys whose private
	// bundle this device cannot open (usually a different passcode).
	ErrBundleUnreadable = errors.New("sharedws: account keys could not be opened with this passcode")
	// ErrBundleMismatch means a bundle opened but belongs to another server,
	// another account, or does not match the published public keys.
	ErrBundleMismatch = errors.New("sharedws: account keys do not belong to this account")
	// ErrNoPasscode means the passcode is unknown on this device right now.
	ErrNoPasscode = errors.New("sharedws: passcode is not available")
	// ErrNotShared means the workspace has no key wraps yet.
	ErrNotShared = errors.New("sharedws: workspace is not shared")
	// ErrAwaitingApproval means a member joined but the owner has not yet
	// sent them the workspace key.
	ErrAwaitingApproval = errors.New("sharedws: waiting for the owner to finish adding you")
	// ErrOwnerProofInvalid means the invite's owner keys do not match the
	// link secret: the link was altered or the server substituted keys.
	ErrOwnerProofInvalid = errors.New("sharedws: invite owner keys failed verification")
	// ErrInviteUnavailable means the invite is expired, revoked or used.
	ErrInviteUnavailable = errors.New("sharedws: invite is no longer available")
	// ErrUnknownKeyVersion means a payload names a key version this device
	// does not hold.
	ErrUnknownKeyVersion = errors.New("sharedws: workspace key version is not available")
	// ErrDowngrade means a shared workspace returned a legacy envelope where
	// only shared envelopes are accepted.
	ErrDowngrade = errors.New("sharedws: refusing a legacy envelope for a shared workspace")
	// ErrNoPinnedOwnerKey means a member binding lacks the pinned owner key.
	ErrNoPinnedOwnerKey = errors.New("sharedws: owner signing key was not pinned")
	// ErrInvalidBinding means a binding has an empty required field.
	ErrInvalidBinding = errors.New("sharedws: workspace binding is incomplete")
	// ErrAccessEnded means the server no longer lets this member reach the
	// owner's workspace: the owner removed them, or deleted the workspace.
	ErrAccessEnded = errors.New("sharedws: this account no longer has access to the shared workspace")
)

// MemberAccessError classifies an error from a request a member device made
// for the owner's workspace. The server answers NotFound, and only NotFound,
// when the caller cannot reach a workspace (it never says whether the
// workspace exists), so for a member binding that answer means access has
// ended and the error is wrapped with ErrAccessEnded. Any other error,
// including PermissionDenied (read-only access, the owner's lapsed cloud
// plan) and every transient failure, and any error on an owner binding, is
// returned unchanged so sync retries it.
func MemberAccessError(b Binding, err error) error {
	if err == nil || b.IsOwner() || errors.Is(err, ErrAccessEnded) || !rpcprotocol.IsCode(err, "NotFound") {
		return err
	}
	return fmt.Errorf("%w: %w", ErrAccessEnded, err)
}
