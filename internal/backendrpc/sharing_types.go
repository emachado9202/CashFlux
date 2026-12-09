// SPDX-License-Identifier: MIT

package backendrpc

// Sharing method names identify the v2 shared-workspace service methods on
// the JSON gRPC wire. Every method requires an authenticated caller except
// GetInvite, which an invitee calls before they have an account.
const (
	MethodSharingPutAccountKeys         = "/cashflux.v2.Sharing/PutAccountKeys"
	MethodSharingGetAccountKeys         = "/cashflux.v2.Sharing/GetAccountKeys"
	MethodSharingCreateInvite           = "/cashflux.v2.Sharing/CreateInvite"
	MethodSharingGetInvite              = "/cashflux.v2.Sharing/GetInvite"
	MethodSharingAcceptInvite           = "/cashflux.v2.Sharing/AcceptInvite"
	MethodSharingListPendingAcceptances = "/cashflux.v2.Sharing/ListPendingAcceptances"
	MethodSharingPutKeyWraps            = "/cashflux.v2.Sharing/PutKeyWraps"
	MethodSharingGetMyKeyWraps          = "/cashflux.v2.Sharing/GetMyKeyWraps"
	MethodSharingListMembers            = "/cashflux.v2.Sharing/ListMembers"
	MethodSharingRemoveMember           = "/cashflux.v2.Sharing/RemoveMember"
	MethodSharingRevokeInvite           = "/cashflux.v2.Sharing/RevokeInvite"
	MethodSharingListSharedWorkspaces   = "/cashflux.v2.Sharing/ListSharedWorkspaces"
)

// Invite status values reported by GetInvite.
const (
	InviteStatusPending   = "pending"
	InviteStatusAccepted  = "accepted"
	InviteStatusCompleted = "completed"
	InviteStatusExpired   = "expired"
	InviteStatusRevoked   = "revoked"
)

// Workspace member roles.
const (
	WorkspaceRoleOwner  = "owner"
	WorkspaceRoleEditor = "editor"
)

// PutAccountKeysRequest publishes the caller's public keys and the private
// bundle encrypted under their passcode. ExpectedVersion is compare-and-swap:
// 0 creates the row, otherwise it must equal the stored version.
type PutAccountKeysRequest struct {
	SignPublic      []byte `json:"signPublic"`
	KEMPublic       []byte `json:"kemPublic"`
	PrivateBundle   []byte `json:"privateBundle"`
	ExpectedVersion int64  `json:"expectedVersion"`
}

// PutAccountKeysResponse reports the stored version and whether it advanced.
type PutAccountKeysResponse struct {
	Version int64 `json:"version"`
	Updated bool  `json:"updated"`
}

// GetAccountKeysRequest asks for an account's keys; empty UserID means self.
type GetAccountKeysRequest struct {
	UserID string `json:"userId,omitempty"`
}

// GetAccountKeysResponse carries an account's public keys. PrivateBundle is
// returned only when the caller asks for their own keys.
type GetAccountKeysResponse struct {
	Found         bool   `json:"found"`
	UserID        string `json:"userId,omitempty"`
	Username      string `json:"username,omitempty"`
	SignPublic    []byte `json:"signPublic,omitempty"`
	KEMPublic     []byte `json:"kemPublic,omitempty"`
	PrivateBundle []byte `json:"privateBundle,omitempty"`
	Version       int64  `json:"version,omitempty"`
}

// CreateInviteRequest creates a single-use invite to the caller's own
// workspace. The server stores only sha256(Token). TTLSeconds is capped at
// 7 days; zero or negative means the 7-day maximum.
type CreateInviteRequest struct {
	Workspace  string `json:"workspace"`
	Token      string `json:"token"`
	OwnerProof []byte `json:"ownerProof"`
	TTLSeconds int64  `json:"ttlSeconds,omitempty"`
}

// CreateInviteResponse returns when the invite expires (RFC 3339, UTC).
type CreateInviteResponse struct {
	ExpiresAt string `json:"expiresAt"`
}

// GetInviteRequest looks up an invite by its token. It needs no session.
type GetInviteRequest struct {
	Token string `json:"token"`
}

// GetInviteResponse describes an invite so the invitee can verify the owner's
// keys against the link secret before joining.
type GetInviteResponse struct {
	OwnerUserID     string `json:"ownerUserId"`
	OwnerUsername   string `json:"ownerUsername,omitempty"`
	Workspace       string `json:"workspace"`
	OwnerSignPublic []byte `json:"ownerSignPublic,omitempty"`
	OwnerKEMPublic  []byte `json:"ownerKemPublic,omitempty"`
	OwnerProof      []byte `json:"ownerProof,omitempty"`
	ExpiresAt       string `json:"expiresAt"`
	Status          string `json:"status"`
}

// AcceptInviteRequest records the caller's acceptance of an invite. The keys
// must match the caller's published account keys.
type AcceptInviteRequest struct {
	Token             string `json:"token"`
	InviteeSignPublic []byte `json:"inviteeSignPublic"`
	InviteeKEMPublic  []byte `json:"inviteeKemPublic"`
	InviteeProof      []byte `json:"inviteeProof"`
}

// AcceptInviteResponse names the workspace the caller joined.
type AcceptInviteResponse struct {
	OwnerUserID string `json:"ownerUserId"`
	Workspace   string `json:"workspace"`
}

// ListPendingAcceptancesRequest lists accepted invites awaiting the owner's
// key wraps in one of the caller's workspaces.
type ListPendingAcceptancesRequest struct {
	Workspace string `json:"workspace"`
}

// PendingAcceptance is one accepted, not yet completed invite.
type PendingAcceptance struct {
	TokenHash         string `json:"tokenHash"`
	MemberUserID      string `json:"memberUserId"`
	MemberUsername    string `json:"memberUsername,omitempty"`
	InviteeSignPublic []byte `json:"inviteeSignPublic"`
	InviteeKEMPublic  []byte `json:"inviteeKemPublic"`
	InviteeProof      []byte `json:"inviteeProof"`
}

// ListPendingAcceptancesResponse lists accepted invites awaiting wraps.
type ListPendingAcceptancesResponse struct {
	Items []PendingAcceptance `json:"items"`
}

// KeyWrap is one owner-signed, member-sealed workspace key.
type KeyWrap struct {
	MemberUserID string `json:"memberUserId,omitempty"`
	KeyVersion   int64  `json:"keyVersion"`
	Wrapped      []byte `json:"wrapped"`
	WrappedBy    string `json:"wrappedBy,omitempty"`
}

// PutKeyWrapsRequest stores wraps for members of the caller's workspace.
// CompleteTokenHash, when set, marks that accepted invite completed.
type PutKeyWrapsRequest struct {
	Workspace         string    `json:"workspace"`
	Wraps             []KeyWrap `json:"wraps"`
	CompleteTokenHash string    `json:"completeTokenHash,omitempty"`
}

// PutKeyWrapsResponse is empty.
type PutKeyWrapsResponse struct{}

// GetMyKeyWrapsRequest fetches the caller's wraps for a workspace; empty
// Owner means the caller's own workspace.
type GetMyKeyWrapsRequest struct {
	Owner     string `json:"owner,omitempty"`
	Workspace string `json:"workspace"`
}

// GetMyKeyWrapsResponse returns the caller's wraps, oldest version first, and
// the owner's signing key the wraps must verify against.
type GetMyKeyWrapsResponse struct {
	Wraps           []KeyWrap `json:"wraps"`
	OwnerSignPublic []byte    `json:"ownerSignPublic,omitempty"`
}

// ListMembersRequest lists a workspace's members; empty Owner means the caller.
type ListMembersRequest struct {
	Owner     string `json:"owner,omitempty"`
	Workspace string `json:"workspace"`
}

// WorkspaceMember is one account with access to a workspace. HasCurrentWrap
// reports whether the member holds a wrap at the workspace's newest key
// version.
type WorkspaceMember struct {
	UserID         string `json:"userId"`
	Username       string `json:"username,omitempty"`
	Role           string `json:"role"`
	HasCurrentWrap bool   `json:"hasCurrentWrap"`
}

// ListMembersResponse lists the owner first, then members by join time.
type ListMembersResponse struct {
	Members []WorkspaceMember `json:"members"`
}

// RemoveMemberRequest removes a member from the caller's workspace.
type RemoveMemberRequest struct {
	Workspace    string `json:"workspace"`
	MemberUserID string `json:"memberUserId"`
}

// RemoveMemberResponse is empty.
type RemoveMemberResponse struct{}

// RevokeInviteRequest revokes an invite to the caller's workspace by its
// token hash (lowercase hex sha256 of the token).
type RevokeInviteRequest struct {
	Workspace string `json:"workspace"`
	TokenHash string `json:"tokenHash"`
}

// RevokeInviteResponse is empty.
type RevokeInviteResponse struct{}

// ListSharedWorkspacesRequest is empty.
type ListSharedWorkspacesRequest struct{}

// SharedWorkspace is a workspace the caller belongs to but does not own.
type SharedWorkspace struct {
	OwnerUserID   string `json:"ownerUserId"`
	OwnerUsername string `json:"ownerUsername,omitempty"`
	Workspace     string `json:"workspace"`
	Role          string `json:"role"`
}

// ListSharedWorkspacesResponse lists workspaces shared with the caller.
type ListSharedWorkspacesResponse struct {
	Items []SharedWorkspace `json:"items"`
}
