// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// resolveWorkspaceScope authorizes callerID against the workspace addressed
// by (ownerID, workspaceID) through Store.ResolveWorkspaceAccess and returns
// the effective owner whose storage the request uses. For a shared workspace
// the owner's cloud entitlement is also required, because the owner's plan
// pays for the workspace. A request for the caller's own workspace returns
// callerID without touching the database, so single-user behavior is
// unchanged.
func resolveWorkspaceScope(ctx context.Context, cfg Config, store *Store, callerID, ownerID, workspaceID string, write bool) (string, error) {
	effective, _, err := store.ResolveWorkspaceAccess(ctx, callerID, ownerID, workspaceID, write)
	if err != nil {
		return "", workspaceAccessStatus(err)
	}
	if effective == callerID {
		return effective, nil
	}
	active, err := IsCloudActive(ctx, cfg, store, AuthUser{ID: effective})
	if err != nil {
		return "", status.Error(codes.Internal, "workspace owner entitlement check failed")
	}
	if !active {
		return "", status.Error(codes.PermissionDenied, "the workspace owner's cloud access is not active")
	}
	return effective, nil
}

// requireWorkspaceOwner allows an owner-only action. Addressing the caller's
// own workspace passes; a member of a shared workspace gets PermissionDenied
// and anyone else gets the same NotFound as a missing workspace.
func requireWorkspaceOwner(ctx context.Context, cfg Config, store *Store, callerID, ownerID, workspaceID, action string) error {
	ownerID = strings.TrimSpace(ownerID)
	if ownerID == "" || ownerID == callerID {
		return nil
	}
	if _, err := resolveWorkspaceScope(ctx, cfg, store, callerID, ownerID, workspaceID, false); err != nil {
		return err
	}
	return status.Error(codes.PermissionDenied, "only the workspace owner can "+action)
}

// workspaceAccessStatus maps ResolveWorkspaceAccess errors to gRPC statuses
// without revealing whether a workspace the caller cannot reach exists.
func workspaceAccessStatus(err error) error {
	switch {
	case errors.Is(err, ErrWorkspaceAccessDenied):
		return status.Error(codes.NotFound, "workspace not found")
	case errors.Is(err, ErrWorkspaceReadOnly):
		return status.Error(codes.PermissionDenied, "you can view this workspace but not change it")
	default:
		return status.Error(codes.Internal, "workspace access check failed")
	}
}
