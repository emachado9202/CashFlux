// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// IsCloudActive is the single entitlement seam for sync/AI/blob cloud features.
// Self-host deployments run with billing disabled, which means entitlement is
// always active. Billing-enabled Cloud reads the user's current subscription row.
func IsCloudActive(ctx context.Context, cfg Config, store *Store, user AuthUser) (bool, error) {
	if strings.TrimSpace(user.ID) == "" {
		return false, status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	// A suspended account is denied cloud features regardless of billing mode — this
	// is the operator's moderation lever, so it must apply even on self-host.
	if store != nil {
		if suspended, err := store.IsUserSuspended(user.ID); err != nil {
			return false, err
		} else if suspended {
			return false, nil
		}
	}
	if !cfg.Billing {
		return true, nil
	}
	if store == nil {
		return false, status.Error(codes.FailedPrecondition, "store is not configured")
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	default:
	}
	sub, ok, err := store.GetSubscription(user.ID)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	return subscriptionCloudActive(sub, time.Now().UTC()), nil
}

// validSubscriptionStatus reports whether s is a status an operator may set on a
// subscription. It is the closed set the entitlement seam understands — the active
// verdict in subscriptionCloudActive keys off exactly these — so an admin cannot
// write a free-text status that silently reads as inactive everywhere.
func validSubscriptionStatus(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "active", "trialing", "past_due", "canceled", "none":
		return true
	default:
		return false
	}
}

func subscriptionCloudActive(sub Subscription, now time.Time) bool {
	status := strings.ToLower(strings.TrimSpace(sub.Status))
	switch status {
	case "active":
		return sub.CurrentPeriodEnd.IsZero() || now.Before(sub.CurrentPeriodEnd)
	case "trialing":
		if !sub.TrialEnd.IsZero() {
			return now.Before(sub.TrialEnd)
		}
		return sub.CurrentPeriodEnd.IsZero() || now.Before(sub.CurrentPeriodEnd)
	case "past_due":
		return !sub.CurrentPeriodEnd.IsZero() && now.Before(sub.CurrentPeriodEnd)
	default:
		return false
	}
}

// CloudEntitlementUnaryInterceptor rejects unary calls whose paying account
// has no active cloud entitlement. Usually that is the caller. Two kinds of
// call are left to their handlers, because the workspace owner pays for a
// shared workspace: Sharing RPCs (handlerEntitlementMethods), and workspace
// requests that address another account as Owner, whose handlers check the
// owner's entitlement through resolveWorkspaceScope. The caller must still
// not be suspended.
func CloudEntitlementUnaryInterceptor(cfg Config, store *Store) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if info != nil && (skipsEntitlementCheck(info.FullMethod) || handlerEntitlementMethods[info.FullMethod]) {
			return handler(ctx, req)
		}
		if err := requireRequestEntitlement(ctx, cfg, store, req); err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// CloudEntitlementStreamInterceptor is CloudEntitlementUnaryInterceptor for
// streams. A stream's request is not known until its first message, so for
// owner-scoped streams (ownerScopedStreamMethods) the check runs on that
// first RecvMsg instead of before the handler.
func CloudEntitlementStreamInterceptor(cfg Config, store *Store) grpc.StreamServerInterceptor {
	return func(srv any, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		if info != nil && skipsEntitlementCheck(info.FullMethod) {
			return handler(srv, stream)
		}
		if info != nil && ownerScopedStreamMethods[info.FullMethod] {
			return handler(srv, &entitlementOnFirstRecvStream{ServerStream: stream, check: func(msg any) error {
				return requireRequestEntitlement(stream.Context(), cfg, store, msg)
			}})
		}
		if err := requireCloudEntitlement(stream.Context(), cfg, store); err != nil {
			return err
		}
		return handler(srv, stream)
	}
}

// handlerEntitlementMethods lists the RPCs that enforce entitlement in their
// handlers (see SharingService.requireCallerEntitled).
var handlerEntitlementMethods = map[string]bool{
	backendrpc.MethodSharingPutAccountKeys:         true,
	backendrpc.MethodSharingGetAccountKeys:         true,
	backendrpc.MethodSharingCreateInvite:           true,
	backendrpc.MethodSharingAcceptInvite:           true,
	backendrpc.MethodSharingListPendingAcceptances: true,
	backendrpc.MethodSharingPutKeyWraps:            true,
	backendrpc.MethodSharingGetMyKeyWraps:          true,
	backendrpc.MethodSharingListMembers:            true,
	backendrpc.MethodSharingRemoveMember:           true,
	backendrpc.MethodSharingRevokeInvite:           true,
	backendrpc.MethodSharingListSharedWorkspaces:   true,
}

// ownerScopedStreamMethods lists the streams whose first message may address
// a shared workspace by Owner.
var ownerScopedStreamMethods = map[string]bool{
	backendrpc.MethodBlobSyncWatch:    true,
	backendrpc.MethodBlobUploadBlob:   true,
	backendrpc.MethodBlobDownloadBlob: true,
}

// entitlementOnFirstRecvStream runs check on the first message received.
type entitlementOnFirstRecvStream struct {
	grpc.ServerStream
	check   func(msg any) error
	checked bool
}

// RecvMsg receives a message and, the first time, runs the entitlement check
// against it; a failed check is returned in place of the message.
func (s *entitlementOnFirstRecvStream) RecvMsg(m any) error {
	if err := s.ServerStream.RecvMsg(m); err != nil {
		return err
	}
	if s.checked {
		return nil
	}
	s.checked = true
	return s.check(m)
}

// requireRequestEntitlement checks the caller's entitlement unless req
// addresses a workspace owned by someone else. For those the caller must
// only not be suspended; the owner's entitlement and the caller's membership
// are checked by the handler's resolveWorkspaceScope.
func requireRequestEntitlement(ctx context.Context, cfg Config, store *Store, req any) error {
	user, ok := AuthUserFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	owner := strings.TrimSpace(requestedWorkspaceOwner(req))
	if owner == "" || owner == strings.TrimSpace(user.ID) {
		return requireCloudEntitlement(ctx, cfg, store)
	}
	if store != nil {
		suspended, err := store.IsUserSuspended(user.ID)
		if err != nil {
			return status.Error(codes.Internal, "account suspension check failed")
		}
		if suspended {
			return RichAdminSuspendedError("this account has been suspended")
		}
	}
	return nil
}

// requestedWorkspaceOwner returns the Owner a workspace-scoped request
// addresses, or "" when it has none (the caller's own workspace).
func requestedWorkspaceOwner(req any) string {
	switch r := req.(type) {
	case backendrpc.AppendChangesRequest:
		return r.Owner
	case *backendrpc.AppendChangesRequest:
		return r.Owner
	case backendrpc.ListChangesRequest:
		return r.Owner
	case *backendrpc.ListChangesRequest:
		return r.Owner
	case backendrpc.PutSnapshotRequest:
		return r.Owner
	case *backendrpc.PutSnapshotRequest:
		return r.Owner
	case backendrpc.GetSnapshotRequest:
		return r.Owner
	case *backendrpc.GetSnapshotRequest:
		return r.Owner
	case backendrpc.GetKeyringRequest:
		return r.Owner
	case *backendrpc.GetKeyringRequest:
		return r.Owner
	case backendrpc.PutKeyringRequest:
		return r.Owner
	case *backendrpc.PutKeyringRequest:
		return r.Owner
	case backendrpc.BlobSyncDeleteWorkspaceRequest:
		return r.Owner
	case *backendrpc.BlobSyncDeleteWorkspaceRequest:
		return r.Owner
	case backendrpc.WatchRequest:
		return r.Owner
	case *backendrpc.WatchRequest:
		return r.Owner
	case backendrpc.DownloadBlobRequest:
		return r.Owner
	case *backendrpc.DownloadBlobRequest:
		return r.Owner
	case *backendrpc.UploadBlobChunk:
		if r != nil && r.Header != nil {
			return r.Header.Owner
		}
	}
	if scoped, ok := req.(interface{ WorkspaceOwner() string }); ok {
		return scoped.WorkspaceOwner()
	}
	return ""
}

func requireCloudEntitlement(ctx context.Context, cfg Config, store *Store) error {
	user, ok := AuthUserFromContext(ctx)
	if !ok {
		return status.Error(codes.Unauthenticated, "authenticated user is required")
	}
	active, err := IsCloudActive(ctx, cfg, store, user)
	if err != nil {
		return err
	}
	if !active {
		return richEntitlementRejection(ctx, store, user)
	}
	return nil
}

// richEntitlementRejection classifies WHY the caller's cloud entitlement is
// inactive and returns the matching rich error (TODOS.md C428/C433) instead
// of the bare status this used to return, so the client can render a
// suspended/billing-lapsed/no-subscription state without re-deriving it from
// a plain message string. The classification re-reads the same rows
// IsCloudActive just consulted; it does not change the active/inactive
// verdict itself, only what's told to the caller after that verdict lands.
func richEntitlementRejection(ctx context.Context, store *Store, user AuthUser) error {
	if store != nil {
		if suspended, err := store.IsUserSuspended(user.ID); err == nil && suspended {
			return RichAdminSuspendedError("this account has been suspended")
		}
		if sub, ok, err := store.GetSubscription(user.ID); err == nil && ok {
			return RichBillingLapsedError("your cloud subscription is not active (status: " + sub.Status + ")")
		}
	}
	return RichBillingLapsedError("cloud entitlement is inactive")
}
