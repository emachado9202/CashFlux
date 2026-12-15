// SPDX-License-Identifier: MIT

// Package syncmerge is the pure three-way record merge behind git-like sync
// (docs/GIT_LIKE_SYNC.md, rule 4). A record is one stored row in JSON form:
// usually an object, sometimes a JSON string (key-value settings), which is
// merged as an object when it holds one. Top-level fields merge independently;
// nested objects and arrays are compared as whole values. The same inputs always
// give the same output, and the package has no platform dependencies.
package syncmerge

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

// Result is the outcome of merging one record.
type Result struct {
	// Merged is the merged record when OK, or the automatic part of the merge
	// when not: every field that changed on only one side (or identically on
	// both) has its new value, and each conflicting field keeps its base value
	// (or is absent when the base lacks it). Nil means the record is absent.
	Merged json.RawMessage
	// Conflicting lists, sorted, the top-level fields changed differently on
	// both sides. It is empty for a whole-record conflict (delete against edit,
	// or values that are not objects).
	Conflicting []string
	// Kind classifies a conflict; it is empty when OK.
	Kind syncconflict.Kind
	// OK reports that the merge needs no decision.
	OK bool
}

// Merge three-way merges one record. base is the version both sides started
// from, ours is this device's version, theirs the incoming one; nil (or JSON
// null) means the record does not exist on that side.
func Merge(base, ours, theirs json.RawMessage) Result {
	base, ours, theirs = absentIfNull(base), absentIfNull(ours), absentIfNull(theirs)
	switch {
	case Equal(ours, theirs):
		return Result{Merged: clone(theirs), OK: true}
	case Equal(ours, base):
		return Result{Merged: clone(theirs), OK: true}
	case Equal(theirs, base):
		return Result{Merged: clone(ours), OK: true}
	case ours == nil:
		return Result{Merged: clone(base), Kind: syncconflict.KindDeleteEdit}
	case theirs == nil:
		return Result{Merged: clone(base), Kind: syncconflict.KindEditDelete}
	}
	kind := syncconflict.KindEditEdit
	if base == nil {
		kind = syncconflict.KindCreateCreate
	}
	merged, conflicting, ok := mergeFields(base, ours, theirs, base == nil)
	if !ok {
		return Result{Merged: clone(base), Kind: kind}
	}
	if len(conflicting) == 0 {
		return Result{Merged: merged, OK: true}
	}
	return Result{Merged: merged, Conflicting: conflicting, Kind: kind}
}

// Side picks one side's value for a field.
type Side = syncconflict.Side

// ErrIncompleteChoice means a field-level resolution left a conflicting field
// without a choice, or named a side that does not exist.
var ErrIncompleteChoice = errors.New("syncmerge: every conflicting field needs a choice of this device's or the incoming value")

// ResolveFields builds the final record from an automatic merge (Result.Merged)
// by taking each conflicting field from the chosen side. A field absent on the
// chosen side is removed. It accepts the same object or string-wrapped object
// forms as Merge.
func ResolveFields(autoMerged, ours, theirs json.RawMessage, conflicting []string, choices map[string]Side) (json.RawMessage, error) {
	if len(conflicting) == 0 {
		return nil, fmt.Errorf("%w: this record has no separate fields to choose from", ErrIncompleteChoice)
	}
	for _, field := range conflicting {
		side := choices[field]
		if side != syncconflict.SideOurs && side != syncconflict.SideTheirs {
			return nil, fmt.Errorf("%w (field %q)", ErrIncompleteChoice, field)
		}
	}
	wrapped := isString(autoMerged) || isString(ours) || isString(theirs)
	merged, mergedOK := decodeRecord(autoMerged, wrapped)
	oursObj, oursOK := decodeRecord(ours, wrapped)
	theirsObj, theirsOK := decodeRecord(theirs, wrapped)
	if !mergedOK || !oursOK || !theirsOK {
		return nil, errors.New("syncmerge: record is not an object, so fields cannot be chosen")
	}
	if merged == nil {
		merged = &object{vals: map[string]json.RawMessage{}}
	}
	for _, field := range conflicting {
		src := oursObj
		if choices[field] == syncconflict.SideTheirs {
			src = theirsObj
		}
		if v, ok := src.get(field); ok {
			merged.set(field, v)
		} else {
			merged.remove(field)
		}
	}
	return encodeRecord(merged, wrapped)
}

// Equal reports whether two records hold the same JSON value, ignoring
// whitespace and object key order. Nil and JSON null are both absence.
func Equal(a, b json.RawMessage) bool {
	a, b = absentIfNull(a), absentIfNull(b)
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	if bytes.Equal(a, b) {
		return true
	}
	ca, errA := canonical(a)
	cb, errB := canonical(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ca, cb)
}

// mergeFields merges objects (or string-wrapped objects) field by field.
// created means there is no base: both sides created the record.
func mergeFields(base, ours, theirs json.RawMessage, created bool) (json.RawMessage, []string, bool) {
	wrapped := isString(ours) && isString(theirs) && (base == nil || isString(base))
	b, okB := decodeRecord(base, wrapped)
	o, okO := decodeRecord(ours, wrapped)
	t, okT := decodeRecord(theirs, wrapped)
	if !okB || !okO || !okT || o == nil || t == nil {
		return nil, nil, false
	}
	if b == nil {
		b = &object{vals: map[string]json.RawMessage{}}
	}
	out := &object{vals: map[string]json.RawMessage{}}
	var conflicting []string
	for _, key := range unionKeys(o, t, b) {
		bv, inB := b.get(key)
		ov, inO := o.get(key)
		tv, inT := t.get(key)
		switch {
		case inO == inT && (!inO || Equal(ov, tv)):
			if inO {
				out.set(key, ov)
			}
		case !created && inO == inB && (!inO || Equal(ov, bv)):
			if inT {
				out.set(key, tv)
			}
		case !created && inT == inB && (!inT || Equal(tv, bv)):
			if inO {
				out.set(key, ov)
			}
		default:
			conflicting = append(conflicting, key)
			if inB {
				out.set(key, bv)
			}
		}
	}
	sort.Strings(conflicting)
	raw, err := encodeRecord(out, wrapped)
	if err != nil {
		return nil, nil, false
	}
	return raw, conflicting, true
}

// object is a JSON object that remembers its key order, so a merged record
// keeps the field order of the record it came from.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

func (o *object) get(key string) (json.RawMessage, bool) {
	v, ok := o.vals[key]
	return v, ok
}

func (o *object) set(key string, v json.RawMessage) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

func (o *object) remove(key string) {
	if _, ok := o.vals[key]; !ok {
		return
	}
	delete(o.vals, key)
	for i, k := range o.keys {
		if k == key {
			o.keys = append(o.keys[:i:i], o.keys[i+1:]...)
			return
		}
	}
}

// unionKeys lists ours' keys in order, then theirs' new keys, then base's.
func unionKeys(objs ...*object) []string {
	seen := map[string]bool{}
	var out []string
	for _, o := range objs {
		for _, k := range o.keys {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	return out
}

// decodeRecord parses an object, or a JSON string holding an object when
// wrapped. Nil input gives a nil object; anything else not an object fails.
func decodeRecord(raw json.RawMessage, wrapped bool) (*object, bool) {
	raw = absentIfNull(raw)
	if raw == nil {
		return nil, true
	}
	if wrapped {
		var inner string
		if err := json.Unmarshal(raw, &inner); err != nil {
			return nil, false
		}
		raw = json.RawMessage(inner)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, false
	}
	obj := &object{vals: map[string]json.RawMessage{}}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, false
		}
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, false
		}
		obj.set(key, v)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err == nil {
		return nil, false
	}
	return obj, true
}

func encodeRecord(o *object, wrapped bool) (json.RawMessage, error) {
	if o == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		key, err := json.Marshal(k)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteByte(':')
		var compact bytes.Buffer
		if err := json.Compact(&compact, o.vals[k]); err != nil {
			return nil, err
		}
		buf.Write(compact.Bytes())
	}
	buf.WriteByte('}')
	if !wrapped {
		return json.RawMessage(buf.Bytes()), nil
	}
	out, err := json.Marshal(buf.String())
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

func isString(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '"'
}

// canonical re-encodes a JSON value with sorted keys and numbers kept as
// written, so equal values compare equal byte for byte.
func canonical(raw json.RawMessage) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("syncmerge: trailing data after JSON value")
	}
	return json.Marshal(v)
}

func absentIfNull(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil
	}
	return raw
}

func clone(raw json.RawMessage) json.RawMessage {
	if raw == nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

// Field returns the value of a top-level field of an object record.
func Field(record json.RawMessage, field string) (json.RawMessage, bool) {
	obj, ok := decodeRecord(record, false)
	if !ok || obj == nil {
		return nil, false
	}
	return obj.get(field)
}

// WithField returns an object record with one top-level field set to value,
// keeping the order of the other fields. It fails for records that are not
// objects.
func WithField(record json.RawMessage, field string, value json.RawMessage) (json.RawMessage, error) {
	obj, ok := decodeRecord(record, false)
	if !ok || obj == nil {
		return nil, errors.New("syncmerge: record is not an object")
	}
	obj.set(field, value)
	return encodeRecord(obj, false)
}

// KeepMissingFields returns record with every top-level field that from holds
// and record lacks added from from, keeping record's other fields as they are.
// A copy compared without a trusted ancestor cannot say whether a missing
// field was removed on purpose or dropped by an older app build that did not
// know it, so it keeps the field: an older build's copy must never erase
// newer data (a bank link, say) on every device. Records that are not objects,
// or not of the same shape, come back unchanged.
func KeepMissingFields(record, from json.RawMessage) json.RawMessage {
	wrapped := isString(record) && isString(from)
	r, okR := decodeRecord(record, wrapped)
	f, okF := decodeRecord(from, wrapped)
	if !okR || !okF || r == nil || f == nil {
		return record
	}
	added := false
	for _, k := range f.keys {
		if _, ok := r.get(k); !ok {
			v, _ := f.get(k)
			r.set(k, v)
			added = true
		}
	}
	if !added {
		return record
	}
	out, err := encodeRecord(r, wrapped)
	if err != nil {
		return record
	}
	return out
}
