// SPDX-License-Identifier: MIT

package syncconflictview

import (
	"errors"
	"fmt"
	"sort"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

// Errors returned when a decision does not fit its conflicted record. The
// screen maps each to a plain-English message with ErrorMessage.
var (
	// ErrUnknownRecord means the decision names a record that is not conflicted.
	ErrUnknownRecord = errors.New("syncconflictview: no conflict for this record")
	// ErrUnknownChoice means the choice is not one the contract defines.
	ErrUnknownChoice = errors.New("syncconflictview: unknown choice")
	// ErrKeepBothNotAllowed means "keep both" was chosen for a record that was
	// not created on both sides.
	ErrKeepBothNotAllowed = errors.New("syncconflictview: keep both is only for records added on both sides")
	// ErrFieldsNotAllowed means a per-field choice was made for a record whose
	// sides cannot be combined field by field.
	ErrFieldsNotAllowed = errors.New("syncconflictview: per-field choice is not possible for this record")
	// ErrMissingField means a conflicting field has no choice.
	ErrMissingField = errors.New("syncconflictview: a field has no choice")
	// ErrUnknownField means a choice names a field that is not conflicting.
	ErrUnknownField = errors.New("syncconflictview: choice for a field that needs no decision")
	// ErrBadSide means a field choice is neither ours nor theirs.
	ErrBadSide = errors.New("syncconflictview: unknown side")
	// ErrDuplicate means two decisions name the same record.
	ErrDuplicate = errors.New("syncconflictview: two decisions for one record")
)

// Decide builds a whole-record decision (ours, theirs or both) and checks it.
func Decide(it syncconflict.Item, choice syncconflict.Choice) (syncconflict.Resolution, error) {
	r := syncconflict.Resolution{Table: it.Table, ID: it.ID, Choice: choice}
	if err := Validate(it, r); err != nil {
		return syncconflict.Resolution{}, err
	}
	return r, nil
}

// DecideFields builds a per-field decision from the person's picks and checks
// that every conflicting field has exactly one valid pick.
func DecideFields(it syncconflict.Item, picks map[string]syncconflict.Side) (syncconflict.Resolution, error) {
	fields := make(map[string]syncconflict.Side, len(picks))
	for k, v := range picks {
		fields[k] = v
	}
	r := syncconflict.Resolution{Table: it.Table, ID: it.ID, Choice: syncconflict.ChoiceFields, Fields: fields}
	if err := Validate(it, r); err != nil {
		return syncconflict.Resolution{}, err
	}
	return r, nil
}

// CurrentPicks keeps only the picks for fields that still need a decision, so a
// pick made before a pull narrowed the conflict can never block "Apply".
func CurrentPicks(it syncconflict.Item, picks map[string]syncconflict.Side) map[string]syncconflict.Side {
	out := make(map[string]syncconflict.Side, len(it.ConflictingFields))
	for _, f := range it.ConflictingFields {
		if s, ok := picks[f]; ok {
			out[f] = s
		}
	}
	return out
}

// MissingPicks lists, sorted, the conflicting fields that have no valid pick.
func MissingPicks(it syncconflict.Item, picks map[string]syncconflict.Side) []string {
	var missing []string
	for _, f := range it.ConflictingFields {
		if s := picks[f]; s != syncconflict.SideOurs && s != syncconflict.SideTheirs {
			missing = append(missing, f)
		}
	}
	sort.Strings(missing)
	return missing
}

// Validate checks one decision against its conflicted record.
func Validate(it syncconflict.Item, r syncconflict.Resolution) error {
	if r.Table != it.Table || r.ID != it.ID {
		return ErrUnknownRecord
	}
	_, oursOK := decodeObject(it.Ours)
	_, theirsOK := decodeObject(it.Theirs)
	switch r.Choice {
	case syncconflict.ChoiceOurs, syncconflict.ChoiceTheirs:
		if len(r.Fields) > 0 {
			return ErrUnknownField
		}
		return nil
	case syncconflict.ChoiceBoth:
		if it.Kind != syncconflict.KindCreateCreate || !oursOK || !theirsOK {
			return ErrKeepBothNotAllowed
		}
		return nil
	case syncconflict.ChoiceFields:
		if !canChooseFields(it, oursOK, theirsOK) {
			return ErrFieldsNotAllowed
		}
		want := map[string]bool{}
		for _, f := range it.ConflictingFields {
			want[f] = true
		}
		for f, side := range r.Fields {
			if !want[f] {
				return fmt.Errorf("%w: %s", ErrUnknownField, f)
			}
			if side != syncconflict.SideOurs && side != syncconflict.SideTheirs {
				return fmt.Errorf("%w: %s", ErrBadSide, f)
			}
		}
		if missing := MissingPicks(it, r.Fields); len(missing) > 0 {
			return fmt.Errorf("%w: %s", ErrMissingField, missing[0])
		}
		return nil
	default:
		return ErrUnknownChoice
	}
}

// ValidateAll checks a batch of decisions against the conflicted records: each
// must name a conflicted record, at most once, and fit it.
func ValidateAll(items []syncconflict.Item, rs []syncconflict.Resolution) error {
	byKey := make(map[string]syncconflict.Item, len(items))
	for _, it := range items {
		byKey[RecordKey(it.Table, it.ID)] = it
	}
	seen := make(map[string]bool, len(rs))
	for _, r := range rs {
		key := RecordKey(r.Table, r.ID)
		it, ok := byKey[key]
		if !ok {
			return fmt.Errorf("%w: %s", ErrUnknownRecord, key)
		}
		if seen[key] {
			return fmt.Errorf("%w: %s", ErrDuplicate, key)
		}
		seen[key] = true
		if err := Validate(it, r); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
	}
	return nil
}

// Bulk builds one whole-record decision per conflicted record, for "Keep all
// from this device" (ours) and "Keep all incoming" (theirs).
func Bulk(items []syncconflict.Item, choice syncconflict.Choice) ([]syncconflict.Resolution, error) {
	if choice != syncconflict.ChoiceOurs && choice != syncconflict.ChoiceTheirs {
		return nil, ErrUnknownChoice
	}
	out := make([]syncconflict.Resolution, 0, len(items))
	for _, it := range items {
		out = append(out, syncconflict.Resolution{Table: it.Table, ID: it.ID, Choice: choice})
	}
	return out, ValidateAll(items, out)
}

// ErrorMessage explains a decision or save error in plain English. Errors that
// do not come from this package (for example from the sync engine) get a
// general "could not save" message; the caller logs the detail.
func ErrorMessage(err error, t Translate) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrMissingField):
		return tr(t, "syncConflicts.errMissingField")
	case errors.Is(err, ErrUnknownRecord):
		return tr(t, "syncConflicts.errGone")
	case errors.Is(err, ErrKeepBothNotAllowed), errors.Is(err, ErrFieldsNotAllowed),
		errors.Is(err, ErrUnknownField), errors.Is(err, ErrBadSide),
		errors.Is(err, ErrUnknownChoice), errors.Is(err, ErrDuplicate):
		return tr(t, "syncConflicts.errInvalid")
	default:
		return tr(t, "syncConflicts.errSave")
	}
}
