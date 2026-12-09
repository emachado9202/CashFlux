// SPDX-License-Identifier: MIT

// Package syncconflict defines the per-record sync conflict contract shared by
// the git-like sync engine (which produces conflicts) and the conflicts screen
// (which shows them and collects the user's decisions). See docs/GIT_LIKE_SYNC.md.
package syncconflict

import (
	"context"
	"encoding/json"
	"time"
)

// Kind classifies how the two sides of a conflict changed the same record.
type Kind string

const (
	// KindEditEdit means both sides changed at least one shared field differently.
	KindEditEdit Kind = "edit-edit"
	// KindDeleteEdit means this device deleted the record and the incoming side edited it.
	KindDeleteEdit Kind = "delete-edit"
	// KindEditDelete means this device edited the record and the incoming side deleted it.
	KindEditDelete Kind = "edit-delete"
	// KindCreateCreate means both sides created a record with the same ID and different content.
	KindCreateCreate Kind = "create-create"
)

// Item is one conflicted record awaiting the user's decision.
//
// Base, Ours and Theirs are JSON objects (one row each); a nil value means the
// record does not exist on that side (never created, or deleted).
// ConflictingFields lists the top-level fields changed differently on both
// sides, sorted; fields changed on only one side are already merged into
// AutoMerged and need no decision.
type Item struct {
	Table             string          `json:"table"`
	ID                string          `json:"id"`
	DisplayName       string          `json:"displayName"`
	Kind              Kind            `json:"kind"`
	Base              json.RawMessage `json:"base,omitempty"`
	Ours              json.RawMessage `json:"ours,omitempty"`
	Theirs            json.RawMessage `json:"theirs,omitempty"`
	AutoMerged        json.RawMessage `json:"autoMerged,omitempty"`
	ConflictingFields []string        `json:"conflictingFields,omitempty"`
	OursChangedAt     time.Time       `json:"oursChangedAt"`
	TheirsChangedAt   time.Time       `json:"theirsChangedAt"`
	TheirsSeq         int64           `json:"theirsSeq"`
	TheirsDevice      string          `json:"theirsDevice,omitempty"`
	TheirsAuthor      string          `json:"theirsAuthor,omitempty"`
}

// Choice is the user's decision for one conflicted record.
type Choice string

const (
	// ChoiceOurs keeps this device's version (accept current).
	ChoiceOurs Choice = "ours"
	// ChoiceTheirs keeps the incoming version (accept incoming).
	ChoiceTheirs Choice = "theirs"
	// ChoiceFields picks per field; Resolution.Fields must cover every
	// ConflictingFields entry.
	ChoiceFields Choice = "fields"
	// ChoiceBoth keeps both records (create-create only); this device's record
	// gets a new ID.
	ChoiceBoth Choice = "both"
)

// Side names one side of a field-level choice.
type Side string

const (
	// SideOurs takes this device's value for a field.
	SideOurs Side = "ours"
	// SideTheirs takes the incoming value for a field.
	SideTheirs Side = "theirs"
)

// Resolution records the decision for one conflicted record.
type Resolution struct {
	Table  string          `json:"table"`
	ID     string          `json:"id"`
	Choice Choice          `json:"choice"`
	Fields map[string]Side `json:"fields,omitempty"`
}

// Resolver is implemented by the sync engine and consumed by the conflicts
// screen. Resolve validates every resolution before applying any, turns them
// into local commits based on the incoming versions, and schedules a push.
type Resolver interface {
	Conflicts() []Item
	Resolve(ctx context.Context, resolutions []Resolution) error
}
