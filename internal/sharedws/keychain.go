// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"crypto/rand"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/keyring"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// Binding ties a workspace on this device to the shared workspace on the
// server. For the owner, LocalID and WorkspaceID are the same and
// OwnerUserID equals SelfUserID. For a member, LocalID is a device-local id
// (server workspace ids are unique only per owner) and OwnerSign holds the
// owner signing key pinned when the member joined.
type Binding struct {
	ServerID      string `json:"serverId"`
	OwnerUserID   string `json:"ownerUserId"`
	OwnerUsername string `json:"ownerUsername,omitempty"`
	WorkspaceID   string `json:"workspaceId"`
	SelfUserID    string `json:"selfUserId"`
	LocalID       string `json:"localId"`
	OwnerSign     []byte `json:"ownerSign,omitempty"`
}

// IsOwner reports whether this device's account owns the workspace.
func (b Binding) IsOwner() bool { return b.OwnerUserID != "" && b.OwnerUserID == b.SelfUserID }

// Validate reports whether every required field is set.
func (b Binding) Validate() error {
	for _, v := range []string{b.ServerID, b.OwnerUserID, b.WorkspaceID, b.SelfUserID, b.LocalID} {
		if strings.TrimSpace(v) == "" {
			return ErrInvalidBinding
		}
	}
	if !b.IsOwner() && len(b.OwnerSign) != sharing.SignPublicKeySize {
		return ErrNoPinnedOwnerKey
	}
	return nil
}

// RequestOwner is the Owner field for sync and sharing requests: empty for
// the owner's own workspace, the owner's user id for a member.
func (b Binding) RequestOwner() string {
	if b.IsOwner() {
		return ""
	}
	return b.OwnerUserID
}

// WrapContext returns the wrap context for member at version.
func (b Binding) WrapContext(member string, version uint32) sharing.WrapContext {
	return sharing.WrapContext{ServerID: b.ServerID, OwnerUserID: b.OwnerUserID, WorkspaceID: b.WorkspaceID, MemberUserID: member, KeyVersion: version}
}

// PayloadScope returns the envelope scope for purpose.
func (b Binding) PayloadScope(purpose string) sharing.PayloadScope {
	return sharing.PayloadScope{ServerID: b.ServerID, OwnerUserID: b.OwnerUserID, WorkspaceID: b.WorkspaceID, Purpose: purpose}
}

// trustedOwnerSign is the key wraps must verify against: this device's own
// signing key when it is the owner, otherwise the key pinned at join.
func (b Binding) trustedOwnerSign(self *sharing.AccountKeys) ([]byte, error) {
	if b.IsOwner() {
		return self.Public().SignPublic, nil
	}
	if len(b.OwnerSign) != sharing.SignPublicKeySize {
		return nil, ErrNoPinnedOwnerKey
	}
	return b.OwnerSign, nil
}

// KeyChain holds every workspace key version this device has opened for one
// workspace. It is safe for concurrent use.
type KeyChain struct {
	mu   sync.RWMutex
	keys map[uint32]*keyring.WorkspaceKey
}

// NewKeyChain returns a chain holding keys.
func NewKeyChain(keys ...*keyring.WorkspaceKey) *KeyChain {
	c := &KeyChain{keys: make(map[uint32]*keyring.WorkspaceKey)}
	for _, k := range keys {
		c.add(k)
	}
	return c
}

func (c *KeyChain) add(k *keyring.WorkspaceKey) {
	if k == nil || k.Destroyed() {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.keys[k.Version()]; old != nil && old != k {
		old.Destroy()
	}
	c.keys[k.Version()] = k
}

// Len reports how many versions the chain holds.
func (c *KeyChain) Len() int {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.keys)
}

// CurrentVersion is the newest version held, or 0 for an empty chain.
func (c *KeyChain) CurrentVersion() uint32 {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	var max uint32
	for v := range c.keys {
		if v > max {
			max = v
		}
	}
	return max
}

// Current returns the newest key, which seals all new data.
func (c *KeyChain) Current() (*keyring.WorkspaceKey, error) {
	v := c.CurrentVersion()
	if v == 0 {
		return nil, ErrNotShared
	}
	return c.Lookup(v)
}

// Lookup returns the key for version, or ErrUnknownKeyVersion.
func (c *KeyChain) Lookup(version uint32) (*keyring.WorkspaceKey, error) {
	if c == nil {
		return nil, ErrUnknownKeyVersion
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	k := c.keys[version]
	if k == nil {
		return nil, fmt.Errorf("%w: version %d", ErrUnknownKeyVersion, version)
	}
	return k, nil
}

// Versions lists the held versions in ascending order.
func (c *KeyChain) Versions() []uint32 {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]uint32, 0, len(c.keys))
	for v := range c.keys {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Destroy wipes every key in the chain.
func (c *KeyChain) Destroy() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for v, k := range c.keys {
		k.Destroy()
		delete(c.keys, v)
	}
}

// LoadKeyChain fetches this account's wraps for the workspace and opens
// each one, verifying the owner's signature against the trusted key. A wrap
// that fails verification is an error: it means tampering, not a missing key.
// An empty result returns an empty chain and no error.
func LoadKeyChain(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding) (*KeyChain, error) {
	if err := b.Validate(); err != nil {
		return nil, err
	}
	trusted, err := b.trustedOwnerSign(self)
	if err != nil {
		return nil, err
	}
	resp, err := rpc.GetMyKeyWraps(ctx, backendrpc.GetMyKeyWrapsRequest{Owner: b.RequestOwner(), Workspace: b.WorkspaceID})
	if err != nil {
		return nil, fmt.Errorf("sharedws: load key wraps: %w", MemberAccessError(b, err))
	}
	chain := NewKeyChain()
	for _, w := range resp.Wraps {
		if w.KeyVersion <= 0 || w.KeyVersion > int64(^uint32(0)) {
			chain.Destroy()
			return nil, fmt.Errorf("%w: key version %d", sharing.ErrMalformed, w.KeyVersion)
		}
		v := uint32(w.KeyVersion)
		wk, err := sharing.OpenMemberWrap(self, trusted, w.Wrapped, b.WrapContext(b.SelfUserID, v))
		if err != nil {
			chain.Destroy()
			return nil, fmt.Errorf("sharedws: open key version %d: %w", v, err)
		}
		chain.add(wk)
	}
	return chain, nil
}

// LoadKeyChainSkippingOld is LoadKeyChain for a device catching up on a
// workspace: an older key version whose wrap does not open is skipped and
// reported instead of failing the whole chain, so the device can still use
// the workspace. The newest version must open: skipping it would leave the
// device sealing new data with an older key that a removed member may hold.
func LoadKeyChainSkippingOld(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding) (*KeyChain, []uint32, error) {
	if err := b.Validate(); err != nil {
		return nil, nil, err
	}
	trusted, err := b.trustedOwnerSign(self)
	if err != nil {
		return nil, nil, err
	}
	resp, err := rpc.GetMyKeyWraps(ctx, backendrpc.GetMyKeyWrapsRequest{Owner: b.RequestOwner(), Workspace: b.WorkspaceID})
	if err != nil {
		return nil, nil, fmt.Errorf("sharedws: load key wraps: %w", MemberAccessError(b, err))
	}
	return openWraps(self, trusted, b, resp.Wraps)
}

// openWraps opens wraps into a chain, skipping older versions that fail to
// open (reported in skipped) and failing when the newest one does.
func openWraps(self *sharing.AccountKeys, trusted []byte, b Binding, wraps []backendrpc.KeyWrap) (*KeyChain, []uint32, error) {
	var newest int64
	for _, w := range wraps {
		if w.KeyVersion <= 0 || w.KeyVersion > int64(^uint32(0)) {
			return nil, nil, fmt.Errorf("%w: key version %d", sharing.ErrMalformed, w.KeyVersion)
		}
		if w.KeyVersion > newest {
			newest = w.KeyVersion
		}
	}
	chain := NewKeyChain()
	var skipped []uint32
	for _, w := range wraps {
		v := uint32(w.KeyVersion)
		wk, err := sharing.OpenMemberWrap(self, trusted, w.Wrapped, b.WrapContext(b.SelfUserID, v))
		if err != nil {
			if w.KeyVersion == newest {
				chain.Destroy()
				return nil, nil, fmt.Errorf("sharedws: open key version %d: %w", v, err)
			}
			skipped = append(skipped, v)
			continue
		}
		chain.add(wk)
	}
	return chain, skipped, nil
}

// EnsureOwnerKey returns the owner's key chain for a workspace, creating key
// version 1 and its self-wrap when the workspace has none. It re-reads the
// server after writing and returns what the server holds, so two owner
// devices racing to create the first key converge on one key. The returned
// created flag reports whether this call minted the key.
func EnsureOwnerKey(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding) (*KeyChain, bool, error) {
	if !b.IsOwner() {
		return nil, false, fmt.Errorf("%w: only the owner creates workspace keys", ErrInvalidBinding)
	}
	chain, err := LoadKeyChain(ctx, rpc, self, b)
	if err != nil {
		return nil, false, err
	}
	if chain.Len() > 0 {
		return chain, false, nil
	}
	wk, err := keyring.NewWorkspaceKey()
	if err != nil {
		return nil, false, fmt.Errorf("sharedws: create workspace key: %w", err)
	}
	defer wk.Destroy()
	wrapped, err := sharing.SealMemberWrap(self, self.Public(), wk, b.WrapContext(b.SelfUserID, wk.Version()))
	if err != nil {
		return nil, false, fmt.Errorf("sharedws: wrap workspace key: %w", err)
	}
	if _, err := rpc.PutKeyWraps(ctx, backendrpc.PutKeyWrapsRequest{
		Workspace: b.WorkspaceID,
		Wraps:     []backendrpc.KeyWrap{{MemberUserID: b.SelfUserID, KeyVersion: int64(wk.Version()), Wrapped: wrapped}},
	}); err != nil {
		return nil, false, fmt.Errorf("sharedws: store workspace key: %w", err)
	}
	chain, err = LoadKeyChain(ctx, rpc, self, b)
	if err != nil {
		return nil, false, err
	}
	if chain.Len() == 0 {
		return nil, false, fmt.Errorf("%w: the key was not stored", ErrNotShared)
	}
	stored, _ := chain.Current()
	return chain, stored.KeyID() == wk.KeyID(), nil
}

// newKeyVersion mints a fresh random key at version.
func newKeyVersion(version uint32) (*keyring.WorkspaceKey, error) {
	id, err := keyring.NewKeyID()
	if err != nil {
		return nil, err
	}
	material := make([]byte, keyring.KeySize)
	defer clear(material)
	if _, err := rand.Read(material); err != nil {
		return nil, fmt.Errorf("sharedws: generate key: %w", err)
	}
	return keyring.NewWorkspaceKeyFromMaterial(id, version, material)
}

// MemberKeys resolves the verified (pinned) keys of a member. ok is false
// when this account has not verified the member's keys; such a member gets
// no new key until they are confirmed again.
type MemberKeys func(ctx context.Context, memberID string) (keys sharing.PublicKeys, ok bool, err error)

// Rotation is a pending key rotation: the next key version must be above
// From, and Removed lists the members who must not receive it.
type Rotation struct {
	From    uint32
	Removed []string
}

func (r Rotation) removed(id string) bool {
	for _, m := range r.Removed {
		if m == id {
			return true
		}
	}
	return false
}

// RotateResult reports what a rotation did.
type RotateResult struct {
	Version uint32
	// Rewrapped lists members who received the new key.
	Rewrapped []string
	// Unpinned lists members who did not receive it because this account
	// has not verified their keys.
	Unpinned []string
	// AlreadyRotated is true when the chain was already past the rotation's
	// base version, so this call only re-read it.
	AlreadyRotated bool
}

// Rotate creates a key version above r.From and wraps it for the owner and
// every remaining member whose keys this account verified. It never wraps to
// keys that only the server vouches for. It is safe to retry: when the
// server already holds a version above r.From the rotation is treated as
// done. The caller must publish a fresh snapshot afterwards so new data uses
// the new key.
func Rotate(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding, r Rotation, members MemberKeys) (*KeyChain, RotateResult, error) {
	if !b.IsOwner() {
		return nil, RotateResult{}, fmt.Errorf("%w: only the owner rotates keys", ErrInvalidBinding)
	}
	chain, err := LoadKeyChain(ctx, rpc, self, b)
	if err != nil {
		return nil, RotateResult{}, err
	}
	if chain.CurrentVersion() > r.From {
		return chain, RotateResult{Version: chain.CurrentVersion(), AlreadyRotated: true}, nil
	}
	if chain.CurrentVersion() == 0 {
		chain.Destroy()
		return nil, RotateResult{}, ErrNotShared
	}
	list, err := rpc.ListMembers(ctx, backendrpc.ListMembersRequest{Workspace: b.WorkspaceID})
	if err != nil {
		chain.Destroy()
		return nil, RotateResult{}, fmt.Errorf("sharedws: list members: %w", err)
	}
	next := chain.CurrentVersion() + 1
	chain.Destroy()
	wk, err := newKeyVersion(next)
	if err != nil {
		return nil, RotateResult{}, err
	}
	defer wk.Destroy()
	result := RotateResult{Version: next}
	selfWrap, err := sharing.SealMemberWrap(self, self.Public(), wk, b.WrapContext(b.SelfUserID, next))
	if err != nil {
		return nil, RotateResult{}, err
	}
	wraps := []backendrpc.KeyWrap{{MemberUserID: b.SelfUserID, KeyVersion: int64(next), Wrapped: selfWrap}}
	for _, m := range list.Members {
		if m.UserID == b.SelfUserID || m.Role == backendrpc.WorkspaceRoleOwner || r.removed(m.UserID) {
			continue
		}
		pub, ok, err := members(ctx, m.UserID)
		if err != nil {
			return nil, RotateResult{}, fmt.Errorf("sharedws: keys for member %s: %w", m.UserID, err)
		}
		if !ok {
			result.Unpinned = append(result.Unpinned, m.UserID)
			continue
		}
		w, err := sharing.SealMemberWrap(self, pub, wk, b.WrapContext(m.UserID, next))
		if err != nil {
			return nil, RotateResult{}, err
		}
		wraps = append(wraps, backendrpc.KeyWrap{MemberUserID: m.UserID, KeyVersion: int64(next), Wrapped: w})
		result.Rewrapped = append(result.Rewrapped, m.UserID)
	}
	if _, err := rpc.PutKeyWraps(ctx, backendrpc.PutKeyWrapsRequest{Workspace: b.WorkspaceID, Wraps: wraps}); err != nil {
		return nil, RotateResult{}, fmt.Errorf("sharedws: store rotated key: %w", err)
	}
	chain, err = LoadKeyChain(ctx, rpc, self, b)
	if err != nil {
		return nil, RotateResult{}, err
	}
	if chain.CurrentVersion() < next {
		chain.Destroy()
		return nil, RotateResult{}, fmt.Errorf("sharedws: the rotated key was not stored")
	}
	return chain, result, nil
}

// CatchUpWraps sends every key version in chain to each current member who
// lacks the newest one and whose keys this account verified: a member
// skipped by a rotation because this device had not verified them yet, and
// confirmed since. It returns the members it sent keys to and the ones it
// still cannot (unverified).
func CatchUpWraps(ctx context.Context, rpc RPC, self *sharing.AccountKeys, b Binding, chain *KeyChain, members MemberKeys) (sent, unverified []string, err error) {
	if !b.IsOwner() {
		return nil, nil, fmt.Errorf("%w: only the owner sends keys", ErrInvalidBinding)
	}
	if chain.Len() == 0 {
		return nil, nil, ErrNotShared
	}
	list, err := rpc.ListMembers(ctx, backendrpc.ListMembersRequest{Workspace: b.WorkspaceID})
	if err != nil {
		return nil, nil, fmt.Errorf("sharedws: list members: %w", err)
	}
	for _, m := range list.Members {
		if m.UserID == b.SelfUserID || m.Role == backendrpc.WorkspaceRoleOwner || m.HasCurrentWrap {
			continue
		}
		pub, ok, err := members(ctx, m.UserID)
		if err != nil {
			return sent, unverified, fmt.Errorf("sharedws: keys for member %s: %w", m.UserID, err)
		}
		if !ok {
			unverified = append(unverified, m.UserID)
			continue
		}
		wraps := make([]backendrpc.KeyWrap, 0, chain.Len())
		for _, v := range chain.Versions() {
			wk, err := chain.Lookup(v)
			if err != nil {
				return sent, unverified, err
			}
			w, err := sharing.SealMemberWrap(self, pub, wk, b.WrapContext(m.UserID, v))
			if err != nil {
				return sent, unverified, err
			}
			wraps = append(wraps, backendrpc.KeyWrap{MemberUserID: m.UserID, KeyVersion: int64(v), Wrapped: w})
		}
		if _, err := rpc.PutKeyWraps(ctx, backendrpc.PutKeyWrapsRequest{Workspace: b.WorkspaceID, Wraps: wraps}); err != nil {
			return sent, unverified, fmt.Errorf("sharedws: send keys to %s: %w", m.UserID, err)
		}
		sent = append(sent, m.UserID)
	}
	return sent, unverified, nil
}
