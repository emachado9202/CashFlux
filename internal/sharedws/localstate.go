// SPDX-License-Identifier: MIT

package sharedws

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/sharing"
)

// WorkspaceMark is what this device remembers about one shared workspace.
type WorkspaceMark struct {
	Binding Binding `json:"binding"`
	// Migrated is set on an owner device once the workspace's server copy
	// is known to have been republished under the workspace key (this device
	// did it, or the account's sealed bundle records it); invites need it.
	Migrated bool `json:"migrated,omitempty"`
	// LegacyGrace lets an owner device that discovered sharing (rather than
	// performing the migration) read its own older cf1 history until its
	// first complete sync. It is never set for a member. LegacyMaxSeq bounds
	// it: only payloads at or below that sequence number may be cf1.
	LegacyGrace  bool  `json:"legacyGrace,omitempty"`
	LegacyMaxSeq int64 `json:"legacyMaxSeq,omitempty"`
	// Fresh marks a member workspace that has never received data, so its
	// empty local copy is not mistaken for work to protect.
	Fresh bool `json:"fresh,omitempty"`
	// AccessEnded marks a member workspace the server no longer lets this
	// account reach (the owner removed them). Sync stops for it until the
	// person joins again from a new invite, which clears it.
	AccessEnded bool `json:"accessEnded,omitempty"`
	// RotationFrom, when non-zero, records a removal whose key rotation has
	// not finished: the next key version must be above it. Removed lists the
	// members removed since, who must not receive it.
	RotationFrom uint32   `json:"rotationFrom,omitempty"`
	Removed      []string `json:"removed,omitempty"`
}

// NoteRemoval records that member was removed while the server's newest key
// version was current. The pending rotation then has to move past the newer
// of that version and any earlier pending one, so a second removal during
// (or after an interrupted) rotation still rotates.
func (m *WorkspaceMark) NoteRemoval(member string, current uint32) {
	if current > m.RotationFrom {
		m.RotationFrom = current
	}
	for _, id := range m.Removed {
		if id == member {
			return
		}
	}
	m.Removed = append(m.Removed, member)
}

// Rotation returns the pending rotation, if any.
func (m WorkspaceMark) Rotation() (Rotation, bool) {
	if m.RotationFrom == 0 {
		return Rotation{}, false
	}
	return Rotation{From: m.RotationFrom, Removed: append([]string(nil), m.Removed...)}, true
}

// FinishRotation clears a pending rotation once the key version reached is
// above it. A removal recorded after the rotation started stays pending.
func (m *WorkspaceMark) FinishRotation(reached uint32) {
	if m.RotationFrom != 0 && reached > m.RotationFrom {
		m.RotationFrom = 0
		m.Removed = nil
	}
}

// LegacyAllowed reports whether a cf1 (passcode) payload at seq may be read
// in this workspace. Only an owner device catching up on its own history
// from before sharing reads cf1, and only up to the migration snapshot.
func (m WorkspaceMark) LegacyAllowed(seq int64) bool {
	if !m.Binding.IsOwner() || !m.LegacyGrace {
		return false
	}
	return m.LegacyMaxSeq <= 0 || (seq > 0 && seq <= m.LegacyMaxSeq)
}

// NoteSharedSeq tightens the legacy bound when a payload sealed with the
// workspace key is seen at seq: nothing after it can be pre-sharing history.
// On an owner device it also proves the migration was published, so the
// workspace counts as migrated. It reports whether the mark changed.
func (m *WorkspaceMark) NoteSharedSeq(seq int64) bool {
	if !m.LegacyGrace || seq <= 0 {
		return false
	}
	changed := false
	if m.Binding.IsOwner() && !m.Migrated {
		m.Migrated = true
		changed = true
	}
	if m.LegacyMaxSeq <= 0 || seq-1 < m.LegacyMaxSeq {
		m.LegacyMaxSeq = seq - 1
		if m.LegacyMaxSeq == 0 {
			m.LegacyGrace = false
		}
		changed = true
	}
	return changed
}

// PinnedMember is a member's (or an owner's) public keys as verified when
// the invite was completed.
type PinnedMember struct {
	SignPublic []byte `json:"signPublic"`
	KEMPublic  []byte `json:"kemPublic,omitempty"`
}

// LocalState is everything sharing keeps on one device for one account. The
// caller stores it encrypted at rest; it holds invite secrets and private
// key bytes.
type LocalState struct {
	Workspaces map[string]WorkspaceMark `json:"workspaces,omitempty"`
	Invites    map[string]PendingInvite `json:"invites,omitempty"`
	Pins       map[string]PinnedMember  `json:"pins,omitempty"`
	// AccountPrivate is this device's copy of the account's private keys,
	// used when the passcode is unavailable or no longer opens the server
	// copy. AccountOwner names the account it belongs to (empty on copies
	// saved before it was recorded).
	AccountPrivate []byte   `json:"accountPrivate,omitempty"`
	AccountOwner   Identity `json:"accountOwner,omitempty"`
	// AccountPins mirrors the pins of the account bundle this device last
	// loaded, so it can publish them again if the server loses its copy.
	AccountPins AccountPins `json:"accountPins,omitempty"`
}

// CachedAccount returns this device's copy of the account for id, carrying
// the pins recorded on this device before pins were kept in the account
// bundle (Pins, and the owner keys of joined workspaces).
func (s LocalState) CachedAccount(id Identity) CachedAccount {
	c := CachedAccount{Owner: s.AccountOwner, Private: s.AccountPrivate, Pins: s.AccountPins.Clone()}
	if c.Owner == (Identity{}) {
		// A copy saved before its owner was recorded is used only where its
		// keys are checked against the published ones.
		c.Owner = Identity{}
	}
	for key, pin := range s.Pins {
		ws, member, ok := splitPinKey(key)
		if ok {
			c.Pins.Merge(AccountPins{Members: map[string]map[string]PinnedMember{ws: {member: pin}}})
		}
	}
	for _, m := range s.Workspaces {
		b := m.Binding
		if b.IsOwner() || b.ServerID != id.ServerID || b.SelfUserID != id.UserID || len(b.OwnerSign) == 0 {
			continue
		}
		c.Pins.Merge(AccountPins{Owners: map[string]PinnedMember{b.OwnerUserID: {SignPublic: b.OwnerSign}}})
	}
	return c
}

// RememberAccount stores this device's copy of the account.
func (s *LocalState) RememberAccount(id Identity, a *Account) {
	s.AccountPrivate = a.Keys.MarshalPrivate()
	s.AccountOwner = id
	s.AccountPins = a.Pins.Clone()
}

// DecodeLocalState parses stored state; empty input is an empty state.
func DecodeLocalState(raw string) (LocalState, error) {
	var s LocalState
	if raw == "" {
		return s, nil
	}
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return LocalState{}, fmt.Errorf("sharedws: local sharing state is unreadable: %w", err)
	}
	return s, nil
}

// Encode serialises the state.
func (s LocalState) Encode() (string, error) {
	raw, err := json.Marshal(s)
	if err != nil {
		return "", fmt.Errorf("sharedws: encode local sharing state: %w", err)
	}
	return string(raw), nil
}

// Mark returns the mark for a local workspace id.
func (s LocalState) Mark(localID string) (WorkspaceMark, bool) {
	m, ok := s.Workspaces[localID]
	return m, ok
}

// SetMark stores a mark under its binding's local id.
func (s *LocalState) SetMark(m WorkspaceMark) {
	if s.Workspaces == nil {
		s.Workspaces = make(map[string]WorkspaceMark)
	}
	s.Workspaces[m.Binding.LocalID] = m
}

// MemberLocalID returns the local id bound to a member workspace, if any.
func (s LocalState) MemberLocalID(ownerUserID, workspaceID string) (string, bool) {
	for id, m := range s.Workspaces {
		if !m.Binding.IsOwner() && m.Binding.OwnerUserID == ownerUserID && m.Binding.WorkspaceID == workspaceID {
			return id, true
		}
	}
	return "", false
}

// PutInvite implements InviteStore.
func (s *LocalState) PutInvite(p PendingInvite) error {
	if s.Invites == nil {
		s.Invites = make(map[string]PendingInvite)
	}
	s.Invites[p.TokenHash] = p
	return nil
}

// Invite implements InviteStore.
func (s *LocalState) Invite(tokenHash string) (PendingInvite, bool) {
	p, ok := s.Invites[tokenHash]
	return p, ok
}

// DeleteInvite implements InviteStore.
func (s *LocalState) DeleteInvite(tokenHash string) error {
	delete(s.Invites, tokenHash)
	return nil
}

// InvitesFor lists the pending invites for a workspace, newest first,
// dropping ones that expired before now.
func (s *LocalState) InvitesFor(workspaceID string, now time.Time) []PendingInvite {
	var out []PendingInvite
	for hash, p := range s.Invites {
		if p.Expired(now) {
			delete(s.Invites, hash)
			continue
		}
		if p.WorkspaceID == workspaceID {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out
}

func pinKey(ownerWorkspace, memberID string) string { return ownerWorkspace + "\x00" + memberID }

func splitPinKey(key string) (workspace, member string, ok bool) {
	workspace, member, ok = strings.Cut(key, "\x00")
	return workspace, member, ok && workspace != "" && member != ""
}

// PinsFor returns a MemberPins bound to one workspace.
func (s *LocalState) PinsFor(workspaceID string) MemberPins {
	return pinStore{state: s, workspace: workspaceID}
}

// PinnedMember returns the pinned keys for a member of a workspace.
func (s LocalState) PinnedMember(workspaceID, memberID string) (sharing.PublicKeys, bool) {
	p, ok := s.Pins[pinKey(workspaceID, memberID)]
	if !ok {
		return sharing.PublicKeys{}, false
	}
	return sharing.PublicKeys{SignPublic: p.SignPublic, KEMPublic: p.KEMPublic}, true
}

type pinStore struct {
	state     *LocalState
	workspace string
}

// PinMembers implements MemberPins in memory (tests and single-device use).
func (p pinStore) PinMembers(_ context.Context, members map[string]sharing.PublicKeys) error {
	if p.state.Pins == nil {
		p.state.Pins = make(map[string]PinnedMember)
	}
	for id, keys := range members {
		p.state.Pins[pinKey(p.workspace, id)] = pinOf(keys)
	}
	return nil
}
