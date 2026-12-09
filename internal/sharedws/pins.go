// SPDX-License-Identifier: MIT

package sharedws

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/monstercameron/CashFlux/internal/sharing"
)

// AccountPins is the trust an account has established, kept inside the
// passcode-sealed account bundle so every device of the account shares it:
//
//   - Members: for each workspace this account owns, the public keys of each
//     member as verified against the invite secret at approval time. Key
//     rotations wrap only to these keys.
//   - Owners: for each owner whose workspace this account joined, the owner's
//     public keys as verified against the invite link. Key wraps verify
//     against the pinned signing key.
//   - Migrations: for each workspace this account owns that has been shared,
//     the sequence number of the snapshot that republished it under the
//     workspace key. Older passcode-sealed history is accepted only up to it.
//
// The server stores the bundle but cannot read or forge it.
type AccountPins struct {
	Members    map[string]map[string]PinnedMember `json:"members,omitempty"`
	Owners     map[string]PinnedMember            `json:"owners,omitempty"`
	Migrations map[string]int64                   `json:"migrations,omitempty"`
}

// Empty reports whether no pin or migration is recorded.
func (p AccountPins) Empty() bool {
	return len(p.Members) == 0 && len(p.Owners) == 0 && len(p.Migrations) == 0
}

// Clone returns a deep copy.
func (p AccountPins) Clone() AccountPins {
	var out AccountPins
	for ws, members := range p.Members {
		for id, keys := range members {
			out.setMember(ws, id, keys)
		}
	}
	for id, keys := range p.Owners {
		out.setOwner(id, keys)
	}
	for ws, seq := range p.Migrations {
		out.setMigration(ws, seq)
	}
	return out
}

// Equal reports whether p and o hold the same pins and migrations.
func (p AccountPins) Equal(o AccountPins) bool {
	a, errA := p.encode()
	b, errB := o.encode()
	return errA == nil && errB == nil && bytes.Equal(a, b)
}

// Member returns the pinned keys of a member of one of this account's
// workspaces.
func (p AccountPins) Member(workspaceID, memberID string) (sharing.PublicKeys, bool) {
	k, ok := p.Members[workspaceID][memberID]
	if !ok {
		return sharing.PublicKeys{}, false
	}
	return k.Keys(), true
}

// PinMember records a member's verified keys. It reports whether anything
// changed. A later verification (a new invite) replaces an older pin.
func (p *AccountPins) PinMember(workspaceID, memberID string, keys sharing.PublicKeys) bool {
	pin := pinOf(keys)
	if cur, ok := p.Members[workspaceID][memberID]; ok && cur.equal(pin) {
		return false
	}
	p.setMember(workspaceID, memberID, pin)
	return true
}

// Owner returns the pinned keys of an owner whose workspace this account
// joined. KEMPublic may be empty for a pin carried over from an older device.
func (p AccountPins) Owner(ownerUserID string) (PinnedMember, bool) {
	k, ok := p.Owners[ownerUserID]
	return k, ok
}

// PinOwner records an owner's verified keys and reports whether anything
// changed. A pin that already holds the same signing key keeps its key
// agreement key unless the new pin adds one.
func (p *AccountPins) PinOwner(ownerUserID string, keys sharing.PublicKeys) bool {
	pin := pinOf(keys)
	if cur, ok := p.Owners[ownerUserID]; ok {
		if cur.equal(pin) || (bytes.Equal(cur.SignPublic, pin.SignPublic) && len(pin.KEMPublic) == 0) {
			return false
		}
	}
	p.setOwner(ownerUserID, pin)
	return true
}

// Migration returns the sequence number of the snapshot that republished a
// workspace under its key, when this account recorded one.
func (p AccountPins) Migration(workspaceID string) (int64, bool) {
	seq, ok := p.Migrations[workspaceID]
	return seq, ok && seq > 0
}

// RecordMigration records the republishing snapshot's sequence number. The
// first record wins: later snapshots do not move the legacy boundary.
func (p *AccountPins) RecordMigration(workspaceID string, seq int64) bool {
	if seq <= 0 {
		return false
	}
	if _, ok := p.Migration(workspaceID); ok {
		return false
	}
	p.setMigration(workspaceID, seq)
	return true
}

// Merge adds every pin and migration in o that p lacks, keeping p's entry
// where both hold one. It reports whether p changed.
func (p *AccountPins) Merge(o AccountPins) bool {
	changed := false
	for ws, members := range o.Members {
		for id, keys := range members {
			if _, ok := p.Members[ws][id]; !ok {
				p.setMember(ws, id, keys)
				changed = true
			}
		}
	}
	for id, keys := range o.Owners {
		cur, ok := p.Owners[id]
		switch {
		case !ok:
			p.setOwner(id, keys)
			changed = true
		case len(cur.KEMPublic) == 0 && len(keys.KEMPublic) > 0 && bytes.Equal(cur.SignPublic, keys.SignPublic):
			p.setOwner(id, keys)
			changed = true
		}
	}
	for ws, seq := range o.Migrations {
		if p.RecordMigration(ws, seq) {
			changed = true
		}
	}
	return changed
}

func (p *AccountPins) setMember(ws, id string, keys PinnedMember) {
	if p.Members == nil {
		p.Members = make(map[string]map[string]PinnedMember)
	}
	if p.Members[ws] == nil {
		p.Members[ws] = make(map[string]PinnedMember)
	}
	p.Members[ws][id] = keys.clone()
}

func (p *AccountPins) setOwner(id string, keys PinnedMember) {
	if p.Owners == nil {
		p.Owners = make(map[string]PinnedMember)
	}
	p.Owners[id] = keys.clone()
}

func (p *AccountPins) setMigration(ws string, seq int64) {
	if p.Migrations == nil {
		p.Migrations = make(map[string]int64)
	}
	p.Migrations[ws] = seq
}

// encode serialises the pins deterministically (encoding/json sorts map
// keys), so equal pins encode to equal bytes.
func (p AccountPins) encode() ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("sharedws: encode pinned keys: %w", err)
	}
	return raw, nil
}

func decodePins(raw []byte) (AccountPins, error) {
	var p AccountPins
	if len(raw) == 0 {
		return p, nil
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return AccountPins{}, fmt.Errorf("sharedws: pinned keys are unreadable: %w", err)
	}
	return p, nil
}

// Keys returns the pin as public keys.
func (m PinnedMember) Keys() sharing.PublicKeys {
	return sharing.PublicKeys{SignPublic: m.SignPublic, KEMPublic: m.KEMPublic}
}

// Fingerprint is the security code people compare, or "" when the pin does
// not hold both keys.
func (m PinnedMember) Fingerprint() string {
	k := m.Keys()
	if k.Validate() != nil {
		return ""
	}
	return k.Fingerprint()
}

func (m PinnedMember) equal(o PinnedMember) bool {
	return bytes.Equal(m.SignPublic, o.SignPublic) && bytes.Equal(m.KEMPublic, o.KEMPublic)
}

func (m PinnedMember) clone() PinnedMember {
	return PinnedMember{SignPublic: append([]byte(nil), m.SignPublic...), KEMPublic: append([]byte(nil), m.KEMPublic...)}
}

func pinOf(keys sharing.PublicKeys) PinnedMember {
	return PinnedMember{SignPublic: append([]byte(nil), keys.SignPublic...), KEMPublic: append([]byte(nil), keys.KEMPublic...)}
}
