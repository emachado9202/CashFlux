// SPDX-License-Identifier: MIT

package sharedws

import (
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/monstercameron/CashFlux/internal/sharing"
)

// WorkspaceMark is what this device remembers about one shared workspace.
type WorkspaceMark struct {
	Binding Binding `json:"binding"`
	// Migrated is set on the owner device once the workspace's server copy
	// has been republished under the workspace key; invites need it.
	Migrated bool `json:"migrated,omitempty"`
	// LegacyGrace lets an owner device that discovered sharing (rather than
	// performing the migration) read its own older cf1 history until its
	// first complete sync. It is never set for a member.
	LegacyGrace bool `json:"legacyGrace,omitempty"`
	// Fresh marks a member workspace that has never received data, so its
	// empty local copy is not mistaken for work to protect.
	Fresh bool `json:"fresh,omitempty"`
	// RotationFrom, when non-zero, records a removal whose key rotation from
	// that version has not finished; it is resumed on the next unlock.
	RotationFrom uint32 `json:"rotationFrom,omitempty"`
}

// PinnedMember is a member's public keys as verified at approval time.
type PinnedMember struct {
	SignPublic []byte `json:"signPublic"`
	KEMPublic  []byte `json:"kemPublic"`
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
	// copy.
	AccountPrivate []byte `json:"accountPrivate,omitempty"`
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

func (p pinStore) PinMember(memberID string, keys sharing.PublicKeys) error {
	if p.state.Pins == nil {
		p.state.Pins = make(map[string]PinnedMember)
	}
	p.state.Pins[pinKey(p.workspace, memberID)] = PinnedMember{SignPublic: keys.SignPublic, KEMPublic: keys.KEMPublic}
	return nil
}
