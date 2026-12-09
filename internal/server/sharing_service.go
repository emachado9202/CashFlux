// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Sharing input limits. Keys are 32 bytes today; the caps leave room for
// algorithm changes without letting a caller store arbitrary payloads.
const (
	maxSharingPublicKeyBytes  = 256
	maxSharingBundleBytes     = 64 << 10
	maxSharingProofBytes      = 256
	maxSharingWrapBytes       = 64 << 10
	maxSharingWrapsPerCall    = 100
	maxSharingIDLength        = 256
	maxInviteTokenLength      = 256
	sharingCallsPerMinute     = 120
	getInvitePerTokenPerMin   = 20
	getInvitePerIPPerMin      = 30
	getInviteGlobalPerMin     = 600
	getInviteGlobalLimiterKey = "sharing-get-invite:global"

	// minInviteTokenLength is the shortest token CreateInvite accepts: 22
	// characters of unpadded URL-safe base64 carry 128 bits, which is what
	// sharing.NewInviteSecret produces.
	minInviteTokenLength = 22
)

// SharingService implements cashflux.v2.Sharing: account keys, invitations,
// memberships and per-member key wraps for shared workspaces. The server
// stores and relays key material only; it never sees a workspace key and
// never verifies the HMAC proofs, which only the two parties can check.
type SharingService struct {
	store *Store
	cfg   Config
	now   func() time.Time

	callerLimiter          *fixedWindowLimiter
	getInviteLimiter       *fixedWindowLimiter
	getInviteIPLimiter     *fixedWindowLimiter
	getInviteGlobalLimiter *fixedWindowLimiter
}

// NewSharingService creates the v2 sharing service.
func NewSharingService(store *Store, cfg Config) *SharingService {
	return &SharingService{
		store:                  store,
		cfg:                    cfg,
		now:                    func() time.Time { return time.Now().UTC() },
		callerLimiter:          newFixedWindowLimiter(sharingCallsPerMinute),
		getInviteLimiter:       newFixedWindowLimiter(getInvitePerTokenPerMin),
		getInviteIPLimiter:     newFixedWindowLimiter(getInvitePerIPPerMin),
		getInviteGlobalLimiter: newFixedWindowLimiter(getInviteGlobalPerMin),
	}
}

// caller returns the authenticated, live, unsuspended, rate-limited caller.
func (s *SharingService) caller(ctx context.Context) (AuthUser, error) {
	u, ok := AuthUserFromContext(ctx)
	if !ok || strings.TrimSpace(u.ID) == "" {
		return AuthUser{}, status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	if s == nil || s.store == nil {
		return AuthUser{}, status.Error(codes.FailedPrecondition, "sharing store is not configured")
	}
	if deleted, err := s.store.AccountDeleted(u.ID); err != nil {
		return AuthUser{}, status.Error(codes.Internal, "account status check failed")
	} else if deleted {
		return AuthUser{}, status.Error(codes.Unauthenticated, "account has been deleted")
	}
	if suspended, err := s.store.IsUserSuspended(u.ID); err != nil {
		return AuthUser{}, status.Error(codes.Internal, "account suspension check failed")
	} else if suspended {
		return AuthUser{}, status.Error(codes.PermissionDenied, "account is suspended")
	}
	if !s.callerLimiter.allow(u.ID, s.now()) {
		return AuthUser{}, status.Error(codes.ResourceExhausted, "too many sharing requests — try again in a minute")
	}
	return u, nil
}

// requireCallerEntitled enforces the caller's own cloud entitlement. The
// gRPC entitlement interceptor leaves Sharing to its handlers (see
// handlerEntitlementMethods) because the plan that pays is the workspace
// owner's: owner-only actions check the caller, who is the owner; member
// actions check the owner through resolveWorkspaceScope; and the account-key
// directory and revocations need no plan at all.
func (s *SharingService) requireCallerEntitled(ctx context.Context, u AuthUser) error {
	active, err := IsCloudActive(ctx, s.cfg, s.store, u)
	if err != nil {
		return status.Error(codes.Internal, "entitlement check failed")
	}
	if !active {
		return richEntitlementRejection(ctx, s.store, u)
	}
	return nil
}

// workspaceScope resolves (owner, workspace) for a member-or-owner action
// and enforces the paying account's entitlement: the owner's for a shared
// workspace (inside resolveWorkspaceScope), the caller's for their own.
func (s *SharingService) workspaceScope(ctx context.Context, u AuthUser, owner, workspaceID string) (string, error) {
	effective, err := resolveWorkspaceScope(ctx, s.cfg, s.store, u.ID, owner, workspaceID, false)
	if err != nil {
		return "", err
	}
	if effective == u.ID {
		if err := s.requireCallerEntitled(ctx, u); err != nil {
			return "", err
		}
	}
	return effective, nil
}

// ownedLiveWorkspace checks that workspaceID is one of the caller's own live
// v2 workspaces, the only kind that can be shared.
func (s *SharingService) ownedLiveWorkspace(ctx context.Context, ownerID, workspaceID string) error {
	if workspaceID == "" || len(workspaceID) > maxSharingIDLength {
		return status.Error(codes.InvalidArgument, "workspace is required")
	}
	live, err := s.store.blobWorkspaceLive(ctx, ownerID, workspaceID)
	if err != nil {
		return status.Error(codes.Internal, "workspace lookup failed")
	}
	if !live {
		return status.Error(codes.NotFound, "workspace not found")
	}
	return nil
}

func (s *SharingService) audit(ctx context.Context, actorID, action, targetID string) {
	requestID, _ := RequestIDFromContext(ctx)
	_, _ = s.store.AppendAuditEvent(AuditEvent{
		Timestamp:  s.now(),
		ActorID:    actorID,
		Action:     action,
		TargetType: "workspace",
		TargetID:   targetID,
		RequestID:  requestID,
	})
}

func validKeyBytes(b []byte, max int) bool { return len(b) > 0 && len(b) <= max }

func validInviteToken(token string) bool {
	token = strings.TrimSpace(token)
	return token != "" && len(token) <= maxInviteTokenLength
}

// validNewInviteToken is CreateInvite's stricter check: at least
// minInviteTokenLength characters, all from the URL-safe base64 alphabet.
func validNewInviteToken(token string) bool {
	if len(token) < minInviteTokenLength || len(token) > maxInviteTokenLength {
		return false
	}
	for _, c := range token {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func validTokenHash(hash string) bool {
	return validBlobHash(strings.ToLower(strings.TrimSpace(hash)))
}

// PutAccountKeys publishes the caller's public keys and passcode-encrypted
// private bundle with compare-and-swap on ExpectedVersion.
func (s *SharingService) PutAccountKeys(ctx context.Context, req backendrpc.PutAccountKeysRequest) (backendrpc.PutAccountKeysResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.PutAccountKeysResponse{}, err
	}
	if !validKeyBytes(req.SignPublic, maxSharingPublicKeyBytes) || !validKeyBytes(req.KEMPublic, maxSharingPublicKeyBytes) || !validKeyBytes(req.PrivateBundle, maxSharingBundleBytes) || req.ExpectedVersion < 0 {
		return backendrpc.PutAccountKeysResponse{}, status.Error(codes.InvalidArgument, "public keys, a private bundle and a non-negative expected version are required")
	}
	v, ok, err := s.store.putAccountKeys(ctx, u.ID, req.SignPublic, req.KEMPublic, req.PrivateBundle, req.ExpectedVersion, s.now())
	if errors.Is(err, ErrAccountKeysHistoryFull) {
		return backendrpc.PutAccountKeysResponse{}, status.Error(codes.ResourceExhausted, "your account keys have been replaced too many times — contact the server operator")
	}
	if err != nil {
		return backendrpc.PutAccountKeysResponse{}, status.Error(codes.Internal, "account keys could not be stored")
	}
	if ok {
		s.audit(ctx, u.ID, "sharing.account_keys.put", u.ID)
	}
	return backendrpc.PutAccountKeysResponse{Version: v, Updated: ok}, nil
}

// GetAccountKeys returns an account's public keys. Only the caller's own
// request returns the private bundle; another account's keys are returned
// only when the two share a workspace or an invite, and otherwise the
// response is Found=false, exactly as for an unknown account.
func (s *SharingService) GetAccountKeys(ctx context.Context, req backendrpc.GetAccountKeysRequest) (backendrpc.GetAccountKeysResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.GetAccountKeysResponse{}, err
	}
	target := strings.TrimSpace(req.UserID)
	self := target == "" || target == u.ID
	if self {
		target = u.ID
	} else {
		if len(target) > maxSharingIDLength {
			return backendrpc.GetAccountKeysResponse{}, status.Error(codes.InvalidArgument, "user id is too long")
		}
		related, err := s.store.usersShareWorkspaceOrInvite(ctx, u.ID, target)
		if err != nil {
			return backendrpc.GetAccountKeysResponse{}, status.Error(codes.Internal, "sharing relation check failed")
		}
		if !related {
			return backendrpc.GetAccountKeysResponse{Found: false}, nil
		}
	}
	k, ok, err := s.store.getAccountKeys(ctx, target)
	if err != nil {
		return backendrpc.GetAccountKeysResponse{}, status.Error(codes.Internal, "account keys lookup failed")
	}
	if !ok {
		return backendrpc.GetAccountKeysResponse{Found: false}, nil
	}
	out := backendrpc.GetAccountKeysResponse{Found: true, UserID: k.UserID, Username: k.Username, SignPublic: k.SignPublic, KEMPublic: k.KEMPublic, Version: k.Version}
	if self {
		out.PrivateBundle = k.PrivateBundle
	}
	return out, nil
}

// CreateInvite creates a single-use invite to one of the caller's own live
// workspaces. Only sha256(token) is stored. The TTL is capped at 7 days, the
// token must carry at least 128 bits, and an owner may have at most
// maxPendingInvitesPerOwner pending invites.
func (s *SharingService) CreateInvite(ctx context.Context, req backendrpc.CreateInviteRequest) (backendrpc.CreateInviteResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.CreateInviteResponse{}, err
	}
	if err := s.requireCallerEntitled(ctx, u); err != nil {
		return backendrpc.CreateInviteResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	if !validNewInviteToken(strings.TrimSpace(req.Token)) || !validKeyBytes(req.OwnerProof, maxSharingProofBytes) {
		return backendrpc.CreateInviteResponse{}, status.Error(codes.InvalidArgument, "an invite token of at least 22 URL-safe characters and an owner proof are required")
	}
	if err := s.ownedLiveWorkspace(ctx, u.ID, ws); err != nil {
		return backendrpc.CreateInviteResponse{}, err
	}
	ttl := time.Duration(req.TTLSeconds) * time.Second
	if req.TTLSeconds <= 0 || req.TTLSeconds > int64(maxInviteTTL/time.Second) {
		ttl = maxInviteTTL
	}
	now := s.now()
	expires := now.Add(ttl)
	if err := s.store.createWorkspaceInvite(ctx, u.ID, ws, inviteTokenHash(req.Token), req.OwnerProof, now, expires); err != nil {
		if errors.Is(err, ErrInviteAlreadyExists) {
			return backendrpc.CreateInviteResponse{}, status.Error(codes.AlreadyExists, "invite token is already in use")
		}
		if errors.Is(err, ErrTooManyPendingInvites) {
			return backendrpc.CreateInviteResponse{}, status.Error(codes.ResourceExhausted, "you have too many open invites — revoke some or wait for them to expire")
		}
		return backendrpc.CreateInviteResponse{}, status.Error(codes.Internal, "invite could not be stored")
	}
	s.audit(ctx, u.ID, "sharing.invite.create", ws)
	return backendrpc.CreateInviteResponse{ExpiresAt: formatSortableTime(expires)}, nil
}

// GetInvite describes an invite by token. It runs before sign-in, so it is
// rate limited per client address, per token and server-wide, and an
// unknown token is NotFound.
func (s *SharingService) GetInvite(ctx context.Context, req backendrpc.GetInviteRequest) (backendrpc.GetInviteResponse, error) {
	if s == nil || s.store == nil {
		return backendrpc.GetInviteResponse{}, status.Error(codes.FailedPrecondition, "sharing store is not configured")
	}
	if !validInviteToken(req.Token) {
		return backendrpc.GetInviteResponse{}, status.Error(codes.InvalidArgument, "invite token is required")
	}
	hash := inviteTokenHash(req.Token)
	now := s.now()
	ipOK := s.getInviteIPLimiter.allow(rpcClientIP(ctx), now)
	tokenOK := s.getInviteLimiter.allow(hash, now)
	if !ipOK || !tokenOK || !s.getInviteGlobalLimiter.allow(getInviteGlobalLimiterKey, now) {
		return backendrpc.GetInviteResponse{}, status.Error(codes.ResourceExhausted, "too many invite lookups — try again in a minute")
	}
	inv, ok, err := s.store.getWorkspaceInvite(ctx, hash)
	if err != nil {
		return backendrpc.GetInviteResponse{}, status.Error(codes.Internal, "invite lookup failed")
	}
	if !ok {
		return backendrpc.GetInviteResponse{}, status.Error(codes.NotFound, "invite not found")
	}
	out := backendrpc.GetInviteResponse{
		OwnerUserID:   inv.OwnerUserID,
		OwnerUsername: inv.OwnerUsername,
		Workspace:     inv.WorkspaceID,
		OwnerProof:    inv.OwnerProof,
		ExpiresAt:     inv.ExpiresAt,
		Status:        inv.status(now),
	}
	if keys, found, err := s.store.getAccountKeys(ctx, inv.OwnerUserID); err != nil {
		return backendrpc.GetInviteResponse{}, status.Error(codes.Internal, "owner keys lookup failed")
	} else if found {
		out.OwnerSignPublic, out.OwnerKEMPublic = keys.SignPublic, keys.KEMPublic
	}
	return out, nil
}

// AcceptInvite records the caller's acceptance and makes them an editor.
// The caller's published account keys must match the presented keys, an
// invite used to register an account can only be accepted by that account,
// and the invite owner's cloud entitlement (not the caller's) must be active.
func (s *SharingService) AcceptInvite(ctx context.Context, req backendrpc.AcceptInviteRequest) (backendrpc.AcceptInviteResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.AcceptInviteResponse{}, err
	}
	if !validInviteToken(req.Token) || !validKeyBytes(req.InviteeSignPublic, maxSharingPublicKeyBytes) || !validKeyBytes(req.InviteeKEMPublic, maxSharingPublicKeyBytes) || !validKeyBytes(req.InviteeProof, maxSharingProofBytes) {
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.InvalidArgument, "invite token, public keys and proof are required")
	}
	if pending, found, err := s.store.getWorkspaceInvite(ctx, inviteTokenHash(req.Token)); err != nil {
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.Internal, "invite lookup failed")
	} else if found && pending.OwnerUserID != u.ID {
		active, err := IsCloudActive(ctx, s.cfg, s.store, AuthUser{ID: pending.OwnerUserID})
		if err != nil {
			return backendrpc.AcceptInviteResponse{}, status.Error(codes.Internal, "workspace owner entitlement check failed")
		}
		if !active {
			return backendrpc.AcceptInviteResponse{}, status.Error(codes.PermissionDenied, "the workspace owner's cloud access is not active")
		}
	}
	inv, err := s.store.acceptWorkspaceInvite(ctx, inviteTokenHash(req.Token), u.ID, req.InviteeSignPublic, req.InviteeKEMPublic, req.InviteeProof, s.now())
	switch {
	case errors.Is(err, ErrInviteNotFound):
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.NotFound, "invite not found")
	case errors.Is(err, ErrInviteOwnInvite):
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.InvalidArgument, "you cannot accept your own invite")
	case errors.Is(err, ErrInviteUnavailable):
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.FailedPrecondition, "this invite has expired, been revoked, or already been used")
	case errors.Is(err, ErrAccountKeysMismatch):
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.FailedPrecondition, "publish your account keys before accepting, and accept with those same keys")
	case err != nil:
		return backendrpc.AcceptInviteResponse{}, status.Error(codes.Internal, "invite could not be accepted")
	}
	s.audit(ctx, u.ID, "sharing.invite.accept", inv.OwnerUserID+"/"+inv.WorkspaceID)
	return backendrpc.AcceptInviteResponse{OwnerUserID: inv.OwnerUserID, Workspace: inv.WorkspaceID}, nil
}

// ListPendingAcceptances lists accepted invites to the caller's workspace
// that still need the owner's key wrap.
func (s *SharingService) ListPendingAcceptances(ctx context.Context, req backendrpc.ListPendingAcceptancesRequest) (backendrpc.ListPendingAcceptancesResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.ListPendingAcceptancesResponse{}, err
	}
	if err := s.requireCallerEntitled(ctx, u); err != nil {
		return backendrpc.ListPendingAcceptancesResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	if ws == "" {
		return backendrpc.ListPendingAcceptancesResponse{}, status.Error(codes.InvalidArgument, "workspace is required")
	}
	items, err := s.store.listPendingAcceptances(ctx, u.ID, ws)
	if err != nil {
		return backendrpc.ListPendingAcceptancesResponse{}, status.Error(codes.Internal, "pending acceptances lookup failed")
	}
	return backendrpc.ListPendingAcceptancesResponse{Items: items}, nil
}

// PutKeyWraps stores owner-signed key wraps for the owner or members of the
// caller's workspace and optionally completes one accepted invite.
func (s *SharingService) PutKeyWraps(ctx context.Context, req backendrpc.PutKeyWrapsRequest) (backendrpc.PutKeyWrapsResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.PutKeyWrapsResponse{}, err
	}
	if err := s.requireCallerEntitled(ctx, u); err != nil {
		return backendrpc.PutKeyWrapsResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	if len(req.Wraps) == 0 && strings.TrimSpace(req.CompleteTokenHash) == "" {
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.InvalidArgument, "at least one wrap or an invite to complete is required")
	}
	if len(req.Wraps) > maxSharingWrapsPerCall {
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.InvalidArgument, "too many wraps in one request")
	}
	for _, w := range req.Wraps {
		member := strings.TrimSpace(w.MemberUserID)
		if member == "" || len(member) > maxSharingIDLength || w.KeyVersion <= 0 || !validKeyBytes(w.Wrapped, maxSharingWrapBytes) {
			return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.InvalidArgument, "each wrap needs a member, a positive key version and wrapped bytes")
		}
	}
	complete := strings.ToLower(strings.TrimSpace(req.CompleteTokenHash))
	if complete != "" && !validTokenHash(complete) {
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.InvalidArgument, "invite token hash is invalid")
	}
	if err := s.ownedLiveWorkspace(ctx, u.ID, ws); err != nil {
		return backendrpc.PutKeyWrapsResponse{}, err
	}
	err = s.store.putKeyWraps(ctx, u.ID, ws, req.Wraps, complete, s.now())
	switch {
	case errors.Is(err, ErrNotWorkspaceMember):
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.FailedPrecondition, "every wrap must be for the owner or a member of this workspace")
	case errors.Is(err, ErrInviteNotFound):
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.NotFound, "invite not found")
	case errors.Is(err, ErrInviteUnavailable):
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.FailedPrecondition, "this invite has not been accepted or was revoked")
	case err != nil:
		return backendrpc.PutKeyWrapsResponse{}, status.Error(codes.Internal, "key wraps could not be stored")
	}
	s.audit(ctx, u.ID, "sharing.wraps.put", ws)
	return backendrpc.PutKeyWrapsResponse{}, nil
}

// GetMyKeyWraps returns the caller's wraps for a workspace they own or
// belong to, with the owner's signing key.
func (s *SharingService) GetMyKeyWraps(ctx context.Context, req backendrpc.GetMyKeyWrapsRequest) (backendrpc.GetMyKeyWrapsResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.GetMyKeyWrapsResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	if ws == "" {
		return backendrpc.GetMyKeyWrapsResponse{}, status.Error(codes.InvalidArgument, "workspace is required")
	}
	owner, err := s.workspaceScope(ctx, u, req.Owner, ws)
	if err != nil {
		return backendrpc.GetMyKeyWrapsResponse{}, err
	}
	wraps, err := s.store.getMemberKeyWraps(ctx, owner, ws, u.ID)
	if err != nil {
		return backendrpc.GetMyKeyWrapsResponse{}, status.Error(codes.Internal, "key wraps lookup failed")
	}
	out := backendrpc.GetMyKeyWrapsResponse{Wraps: wraps}
	if keys, found, err := s.store.getAccountKeys(ctx, owner); err != nil {
		return backendrpc.GetMyKeyWrapsResponse{}, status.Error(codes.Internal, "owner keys lookup failed")
	} else if found {
		out.OwnerSignPublic = keys.SignPublic
	}
	return out, nil
}

// ListMembers lists a workspace's owner and members. Any member may call it.
func (s *SharingService) ListMembers(ctx context.Context, req backendrpc.ListMembersRequest) (backendrpc.ListMembersResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.ListMembersResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	if ws == "" {
		return backendrpc.ListMembersResponse{}, status.Error(codes.InvalidArgument, "workspace is required")
	}
	owner, err := s.workspaceScope(ctx, u, req.Owner, ws)
	if err != nil {
		return backendrpc.ListMembersResponse{}, err
	}
	members, err := s.store.listWorkspaceMembers(ctx, owner, ws)
	if err != nil {
		return backendrpc.ListMembersResponse{}, status.Error(codes.Internal, "members lookup failed")
	}
	return backendrpc.ListMembersResponse{Members: members}, nil
}

// RemoveMember removes a member and their wraps from the caller's
// workspace and revokes the invites they accepted there. The owner cannot be
// removed. Like RevokeInvite it needs no active plan: withdrawing access
// must always work.
func (s *SharingService) RemoveMember(ctx context.Context, req backendrpc.RemoveMemberRequest) (backendrpc.RemoveMemberResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.RemoveMemberResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	member := strings.TrimSpace(req.MemberUserID)
	if ws == "" || member == "" {
		return backendrpc.RemoveMemberResponse{}, status.Error(codes.InvalidArgument, "workspace and member are required")
	}
	if member == u.ID {
		return backendrpc.RemoveMemberResponse{}, status.Error(codes.InvalidArgument, "the owner cannot be removed")
	}
	removed, err := s.store.removeWorkspaceMember(ctx, u.ID, ws, member, s.now())
	if err != nil {
		return backendrpc.RemoveMemberResponse{}, status.Error(codes.Internal, "member could not be removed")
	}
	if !removed {
		return backendrpc.RemoveMemberResponse{}, status.Error(codes.NotFound, "member not found")
	}
	s.audit(ctx, u.ID, "sharing.member.remove", ws+"/"+member)
	return backendrpc.RemoveMemberResponse{}, nil
}

// RevokeInvite revokes a not-yet-accepted invite to the caller's workspace.
func (s *SharingService) RevokeInvite(ctx context.Context, req backendrpc.RevokeInviteRequest) (backendrpc.RevokeInviteResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.RevokeInviteResponse{}, err
	}
	ws := strings.TrimSpace(req.Workspace)
	hash := strings.ToLower(strings.TrimSpace(req.TokenHash))
	if ws == "" || !validTokenHash(hash) {
		return backendrpc.RevokeInviteResponse{}, status.Error(codes.InvalidArgument, "workspace and invite token hash are required")
	}
	err = s.store.revokeWorkspaceInvite(ctx, u.ID, ws, hash, s.now())
	switch {
	case errors.Is(err, ErrInviteNotFound):
		return backendrpc.RevokeInviteResponse{}, status.Error(codes.NotFound, "invite not found")
	case errors.Is(err, ErrInviteUnavailable):
		return backendrpc.RevokeInviteResponse{}, status.Error(codes.FailedPrecondition, "this invite was already accepted — remove the member instead")
	case err != nil:
		return backendrpc.RevokeInviteResponse{}, status.Error(codes.Internal, "invite could not be revoked")
	}
	s.audit(ctx, u.ID, "sharing.invite.revoke", ws)
	return backendrpc.RevokeInviteResponse{}, nil
}

// ListSharedWorkspaces lists workspaces shared with the caller by others.
func (s *SharingService) ListSharedWorkspaces(ctx context.Context, _ backendrpc.ListSharedWorkspacesRequest) (backendrpc.ListSharedWorkspacesResponse, error) {
	u, err := s.caller(ctx)
	if err != nil {
		return backendrpc.ListSharedWorkspacesResponse{}, err
	}
	items, err := s.store.listSharedWorkspaces(ctx, u.ID)
	if err != nil {
		return backendrpc.ListSharedWorkspacesResponse{}, status.Error(codes.Internal, "shared workspaces lookup failed")
	}
	return backendrpc.ListSharedWorkspacesResponse{Items: items}, nil
}
