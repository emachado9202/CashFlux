// SPDX-License-Identifier: MIT

package syncconflictview

import (
	"sort"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

// Field is one field whose value differs between this device and the incoming
// version.
type Field struct {
	Key   string
	Label string
	// Ours and Theirs are the formatted values on each side.
	Ours   string
	Theirs string
	// Merged is the formatted value the engine already chose for a field that
	// changed on only one side (from Item.AutoMerged, else the incoming row).
	Merged string
	// Conflicting marks a field that needs the person's decision.
	Conflicting bool
}

// Detail is everything the detail pane shows for one conflicted record.
type Detail struct {
	Row
	// IncomingLabel names the incoming column, e.g. "Incoming (Erick's iPhone)".
	IncomingLabel string
	// OursExists and TheirsExists report whether each side still has the record.
	OursExists   bool
	TheirsExists bool
	// Fields lists the fields that differ, conflicting ones first, then by label.
	Fields []Field
	// SameCount counts the fields that are the same on both sides (collapsed).
	SameCount int
	// CanChooseFields reports whether a per-field choice is possible.
	CanChooseFields bool
	// CanKeepBoth reports whether "Keep both" is offered (duplicate creates).
	CanKeepBoth bool
}

// BuildDetail builds the detail pane for one conflicted record.
func BuildDetail(it syncconflict.Item, o Options) Detail {
	ours, oursOK := decodeObject(it.Ours)
	theirs, theirsOK := decodeObject(it.Theirs)
	merged, mergedOK := decodeObject(it.AutoMerged)
	if !mergedOK {
		merged = theirs
	}
	d := Detail{
		Row:           BuildRow(it, o),
		OursExists:    oursOK,
		TheirsExists:  theirsOK,
		CanKeepBoth:   it.Kind == syncconflict.KindCreateCreate && oursOK && theirsOK,
		IncomingLabel: tr(o.T, "syncConflicts.incomingColumn", Source(it, o.T)),
	}
	d.CanChooseFields = canChooseFields(it, oursOK, theirsOK)

	conflicting := map[string]bool{}
	for _, f := range it.ConflictingFields {
		conflicting[f] = true
	}
	deleted := tr(o.T, "syncConflicts.valueDeleted")
	keys := sortedKeys(ours, theirs)
	for _, f := range it.ConflictingFields {
		if _, inOurs := ours[f]; !inOurs {
			if _, inTheirs := theirs[f]; !inTheirs && f != "id" {
				keys = append(keys, f)
			}
		}
	}
	for _, k := range keys {
		ov, tv := ours[k], theirs[k]
		bothSides := oursOK && theirsOK
		if bothSides && !conflicting[k] && sameValue(ov, tv) {
			if !isUnset(ov) {
				d.SameCount++ // a detail empty on both sides is not worth counting
			}
			continue
		}
		if !bothSides && isUnset(ov) && isUnset(tv) {
			continue // nothing worth showing on the side that still has the record
		}
		f := Field{Key: k, Label: FieldLabel(k, o.T), Conflicting: conflicting[k] && bothSides}
		f.Ours, f.Theirs = deleted, deleted
		if oursOK {
			f.Ours = FormatValue(k, ov, o)
		}
		if theirsOK {
			f.Theirs = FormatValue(k, tv, o)
		}
		f.Merged = FormatValue(k, merged[k], o)
		d.Fields = append(d.Fields, f)
	}
	sort.SliceStable(d.Fields, func(i, j int) bool {
		if d.Fields[i].Conflicting != d.Fields[j].Conflicting {
			return d.Fields[i].Conflicting
		}
		return d.Fields[i].Label < d.Fields[j].Label
	})
	return d
}

// canChooseFields reports whether a per-field decision makes sense: both sides
// have the record and the engine named the fields that need a decision.
func canChooseFields(it syncconflict.Item, oursOK, theirsOK bool) bool {
	if !oursOK || !theirsOK || len(it.ConflictingFields) == 0 {
		return false
	}
	return it.Kind == syncconflict.KindEditEdit || it.Kind == syncconflict.KindCreateCreate
}

// ResultField is one line of the "Result" preview.
type ResultField struct {
	Key   string
	Label string
	// Value is the formatted value the record will have; empty when Pending.
	Value string
	// Pending marks a conflicting field with no choice yet.
	Pending bool
	// Conflicting marks a field the person decides.
	Conflicting bool
}

// Result previews the record after a per-field choice: conflicting fields take
// the picked side (or stay pending), and every other differing field keeps the
// value the engine merged automatically.
func (d Detail) Result(picks map[string]syncconflict.Side) []ResultField {
	out := make([]ResultField, 0, len(d.Fields))
	for _, f := range d.Fields {
		r := ResultField{Key: f.Key, Label: f.Label, Conflicting: f.Conflicting}
		switch {
		case !f.Conflicting:
			r.Value = f.Merged
		case picks[f.Key] == syncconflict.SideOurs:
			r.Value = f.Ours
		case picks[f.Key] == syncconflict.SideTheirs:
			r.Value = f.Theirs
		default:
			r.Pending = true
		}
		out = append(out, r)
	}
	return out
}
