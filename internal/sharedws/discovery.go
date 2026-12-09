// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/rpcprotocol"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// ErrSharingUnknown means this device could not find out whether one of its
// workspaces is shared (the server was unreachable, busy, or refused). Sync
// must wait and retry: writing a passcode envelope (cf1) into a workspace
// another device has shared would stop everyone's sync.
var ErrSharingUnknown = errors.New("sharedws: could not check whether this workspace is shared")

// OwnerDiscovery is what an owner device learned about one of its own
// workspaces. When Shared is set, Chain holds the verified key versions and
// Skipped the older versions whose wraps did not open.
type OwnerDiscovery struct {
	Shared  bool
	Chain   *KeyChain
	Skipped []uint32
}

// OwnerKeys supplies this account's keys and the owner binding of the
// workspace being discovered. DiscoverOwner calls it only when the
// workspace has key wraps, so an unshared workspace never needs the account
// keys (or the passcode that unlocks them).
type OwnerKeys func(ctx context.Context) (*sharing.AccountKeys, Binding, error)

// DiscoverOwner asks the server whether another device of this account has
// shared workspaceID, and verifies the key wraps before reporting it shared,
// so nothing is recorded for a workspace whose keys this device cannot open.
// Only a definite answer reports "not shared": no wraps, or a server without
// sharing (Unimplemented) or without the workspace (NotFound). Any other
// failure is ErrSharingUnknown.
func DiscoverOwner(ctx context.Context, rpc RPC, workspaceID string, owner OwnerKeys) (OwnerDiscovery, error) {
	resp, err := rpc.GetMyKeyWraps(ctx, backendrpc.GetMyKeyWrapsRequest{Workspace: workspaceID})
	if err != nil {
		if definitelyUnshared(err) {
			return OwnerDiscovery{}, nil
		}
		return OwnerDiscovery{}, fmt.Errorf("%w: %w", ErrSharingUnknown, err)
	}
	if len(resp.Wraps) == 0 {
		return OwnerDiscovery{}, nil
	}
	self, b, err := owner(ctx)
	if err != nil {
		return OwnerDiscovery{}, fmt.Errorf("%w: %w", ErrSharingUnknown, err)
	}
	if !b.IsOwner() || b.WorkspaceID != workspaceID {
		return OwnerDiscovery{}, fmt.Errorf("%w: only the owner discovers its own sharing", ErrInvalidBinding)
	}
	chain, skipped, err := openWraps(self, self.Public().SignPublic, b, resp.Wraps)
	if err != nil {
		return OwnerDiscovery{}, fmt.Errorf("%w: %w", ErrSharingUnknown, err)
	}
	return OwnerDiscovery{Shared: true, Chain: chain, Skipped: skipped}, nil
}

func definitelyUnshared(err error) bool {
	return rpcprotocol.IsCode(err, "Unimplemented") || rpcprotocol.IsCode(err, "NotFound")
}

// DiscoveryCache remembers, per workspace, the last discovery outcome so the
// sync path does not ask the server on every payload:
//
//   - "not shared" is trusted for UnsharedFor, then asked again, so an owner
//     device notices within that window that another device shared the
//     workspace (a server without sharing is trusted for the session);
//   - a failure is remembered with exponential backoff up to MaxBackoff and
//     keeps failing closed (ErrSharingUnknown) until the next attempt;
//   - "shared" is not cached here: the caller records it durably.
//
// It is safe for concurrent use.
type DiscoveryCache struct {
	Now         func() time.Time
	UnsharedFor time.Duration
	MaxBackoff  time.Duration

	mu      sync.Mutex
	entries map[string]discoveryEntry
}

type discoveryEntry struct {
	unshared bool
	forever  bool
	err      error
	failures int
	until    time.Time
}

func (c *DiscoveryCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// Resolve returns the cached outcome for key when it is still valid, or
// runs discover and caches what it learns. A cached or fresh failure is
// returned as an error wrapping ErrSharingUnknown, never as "not shared".
func (c *DiscoveryCache) Resolve(ctx context.Context, key string, discover func(context.Context) (OwnerDiscovery, error)) (OwnerDiscovery, error) {
	c.mu.Lock()
	if e, ok := c.entries[key]; ok && (e.forever || c.now().Before(e.until)) {
		c.mu.Unlock()
		if e.err != nil {
			return OwnerDiscovery{}, fmt.Errorf("%w (retrying shortly): %w", ErrSharingUnknown, e.err)
		}
		return OwnerDiscovery{}, nil
	}
	c.mu.Unlock()
	d, err := discover(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]discoveryEntry)
	}
	switch {
	case err != nil:
		prev := c.entries[key]
		failures := prev.failures + 1
		c.entries[key] = discoveryEntry{err: err, failures: failures, until: c.now().Add(c.backoff(failures))}
		if !errors.Is(err, ErrSharingUnknown) {
			err = fmt.Errorf("%w: %w", ErrSharingUnknown, err)
		}
		return OwnerDiscovery{}, err
	case d.Shared:
		delete(c.entries, key)
	default:
		c.entries[key] = discoveryEntry{unshared: true, until: c.now().Add(c.UnsharedFor)}
	}
	return d, nil
}

// RecordServerWithoutSharing marks key as unshared for the session.
func (c *DiscoveryCache) RecordServerWithoutSharing(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]discoveryEntry)
	}
	c.entries[key] = discoveryEntry{unshared: true, forever: true}
}

// Forget drops what is cached for key (another device shared it, or the
// session ended).
func (c *DiscoveryCache) Forget(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// Reset drops everything cached.
func (c *DiscoveryCache) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries = nil
}

func (c *DiscoveryCache) backoff(failures int) time.Duration {
	d := 2 * time.Second
	for i := 1; i < failures && d < c.MaxBackoff; i++ {
		d *= 2
	}
	if c.MaxBackoff > 0 && d > c.MaxBackoff {
		d = c.MaxBackoff
	}
	return d
}

// DiscoveredMark is the mark an owner device records for a workspace it
// found shared by another of its devices. migrationSeq is the republishing
// snapshot's sequence number from the account's sealed bundle (0 when it is
// not recorded): with it the workspace counts as migrated and older cf1
// history is accepted only up to that point; without it, this device must
// finish the migration before inviting anyone, and the legacy bound is set
// by the first payload sealed with the workspace key.
func DiscoveredMark(b Binding, migrationSeq int64) WorkspaceMark {
	m := WorkspaceMark{Binding: b, LegacyGrace: true}
	if migrationSeq > 0 {
		m.Migrated = true
		m.LegacyMaxSeq = migrationSeq
	}
	return m
}
