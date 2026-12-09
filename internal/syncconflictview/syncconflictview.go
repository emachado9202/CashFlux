// SPDX-License-Identifier: MIT

// Package syncconflictview turns the sync engine's conflicted records
// (syncconflict.Item) into display rows for the conflicts screen, and builds and
// checks the user's decisions (syncconflict.Resolution) before they reach the
// engine. It is pure Go with no platform dependencies, so every label, value,
// diff and validation rule is unit-tested on native Go; the screen only renders
// what this package returns.
package syncconflictview

import (
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/syncconflict"
)

// Translate resolves a catalog key using the caller's active language. It must
// return the key itself when the key is unknown, like uistate.T.
type Translate func(key string, args ...any) string

// NameLookup resolves a record ID in a table (for example "accounts") to the
// name a person recognizes. It reports false when the record is unknown.
type NameLookup func(table, id string) (string, bool)

// Options carries the caller's translator, name lookup and clock. Lookup may
// be nil; IDs are then shown as they are. Location defaults to UTC and Now to
// the zero time (which only affects whether a year is shown).
type Options struct {
	T        Translate
	Lookup   NameLookup
	Location *time.Location
	Now      time.Time
}

// Row is one conflicted record in the list.
type Row struct {
	// Key identifies the record on the screen: table + "/" + id.
	Key   string
	Table string
	ID    string
	// TestID is the stable data-testid for the row.
	TestID string
	// Title is the record's display name.
	Title string
	Kind  syncconflict.Kind
	// Summary explains in plain English what happened on each side.
	Summary string
	// Source names the other device or person.
	Source string
	// OursWhen and TheirsWhen say when each side last changed the record.
	OursWhen   string
	TheirsWhen string
}

// Group collects the rows for one record type, such as Accounts.
type Group struct {
	Table string
	Title string
	Rows  []Row
}

// groupOrder lists the tables people care about most, first.
var groupOrder = map[string]int{
	"members":      0,
	"accounts":     1,
	"categories":   2,
	"transactions": 3,
	"budgets":      4,
	"goals":        5,
}

// Groups turns conflicted records into rows grouped by record type. Known types
// come first in a fixed order, the rest alphabetically by title; rows within a
// group are sorted by title, then ID, so the list is stable between renders.
func Groups(items []syncconflict.Item, o Options) []Group {
	byTable := map[string]*Group{}
	for _, it := range items {
		g, ok := byTable[it.Table]
		if !ok {
			g = &Group{Table: it.Table, Title: TableTitle(it.Table, o.T)}
			byTable[it.Table] = g
		}
		g.Rows = append(g.Rows, BuildRow(it, o))
	}
	out := make([]Group, 0, len(byTable))
	for _, g := range byTable {
		sort.SliceStable(g.Rows, func(i, j int) bool {
			if g.Rows[i].Title != g.Rows[j].Title {
				return strings.ToLower(g.Rows[i].Title) < strings.ToLower(g.Rows[j].Title)
			}
			return g.Rows[i].ID < g.Rows[j].ID
		})
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		ri, iKnown := groupOrder[out[i].Table]
		rj, jKnown := groupOrder[out[j].Table]
		switch {
		case iKnown && jKnown:
			return ri < rj
		case iKnown != jKnown:
			return iKnown
		case out[i].Title != out[j].Title:
			return out[i].Title < out[j].Title
		default:
			return out[i].Table < out[j].Table
		}
	})
	return out
}

// BuildRow builds the list row for one conflicted record.
func BuildRow(it syncconflict.Item, o Options) Row {
	src := Source(it, o.T)
	return Row{
		Key:        RecordKey(it.Table, it.ID),
		Table:      it.Table,
		ID:         it.ID,
		TestID:     RowTestID(it.Table, it.ID),
		Title:      Title(it, o.T),
		Kind:       it.Kind,
		Summary:    KindSummary(it.Kind, src, o.T),
		Source:     src,
		OursWhen:   When(it.OursChangedAt, o),
		TheirsWhen: When(it.TheirsChangedAt, o),
	}
}

// RecordKey joins a table and ID into the key the screen uses for a record.
func RecordKey(table, id string) string { return table + "/" + id }

var testIDUnsafe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// RowTestID returns "sync-conflict-row-<table>-<id>", with any character that
// is not a letter, digit, dash or underscore replaced by "_" (some IDs, such as
// link-table keys, are JSON arrays).
func RowTestID(table, id string) string {
	return "sync-conflict-row-" + testIDUnsafe.ReplaceAllString(table, "_") + "-" + testIDUnsafe.ReplaceAllString(id, "_")
}

// TableTitle returns the plain-English, plural name of a record type, falling
// back to a readable form of the table name.
func TableTitle(table string, t Translate) string {
	if s, ok := lookupKey(t, "syncConflicts.table."+table); ok {
		return s
	}
	words := strings.Fields(strings.ReplaceAll(table, "_", " "))
	if len(words) == 0 {
		return table
	}
	return capitalize(strings.ToLower(strings.Join(words, " ")))
}

// Title returns the record's display name: the engine's DisplayName, else a
// name-like field from whichever side still has the record, else a fallback
// naming the ID.
func Title(it syncconflict.Item, t Translate) string {
	if s := strings.TrimSpace(it.DisplayName); s != "" {
		return s
	}
	for _, raw := range [][]byte{it.Ours, it.Theirs, it.Base} {
		obj, ok := decodeObject(raw)
		if !ok {
			continue
		}
		for _, k := range []string{"name", "payee", "desc", "title", "label"} {
			if v, ok := obj[k].(string); ok && strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		}
	}
	return tr(t, "syncConflicts.untitled", it.ID)
}

// Source names the incoming side: its device name, its author, both, or a
// generic "another device".
func Source(it syncconflict.Item, t Translate) string {
	dev, who := strings.TrimSpace(it.TheirsDevice), strings.TrimSpace(it.TheirsAuthor)
	switch {
	case dev != "" && who != "":
		return tr(t, "syncConflicts.sourceAuthorDevice", who, dev)
	case dev != "":
		return dev
	case who != "":
		return who
	default:
		return tr(t, "syncConflicts.sourceUnknown")
	}
}

// KindSummary explains a conflict kind in plain English, naming the source.
func KindSummary(k syncconflict.Kind, source string, t Translate) string {
	switch k {
	case syncconflict.KindEditEdit:
		return tr(t, "syncConflicts.kindEditEdit", source)
	case syncconflict.KindDeleteEdit:
		return tr(t, "syncConflicts.kindDeleteEdit", source)
	case syncconflict.KindEditDelete:
		return tr(t, "syncConflicts.kindEditDelete", source)
	case syncconflict.KindCreateCreate:
		return tr(t, "syncConflicts.kindCreateCreate", source)
	default:
		return tr(t, "syncConflicts.kindOther", source)
	}
}

// When formats a change time in the caller's time zone, adding the year only
// when it differs from Now's. A zero time reads as unknown.
func When(at time.Time, o Options) string {
	if at.IsZero() {
		return tr(o.T, "syncConflicts.whenUnknown")
	}
	loc := o.Location
	if loc == nil {
		loc = time.UTC
	}
	local := at.In(loc)
	layout := "Jan 2, 3:04 pm"
	if o.Now.IsZero() || local.Year() != o.Now.In(loc).Year() {
		layout = "Jan 2, 2006, 3:04 pm"
	}
	return local.Format(layout)
}

// tr translates key with args, tolerating a nil translator.
func tr(t Translate, key string, args ...any) string {
	if t == nil {
		return key
	}
	return t(key, args...)
}

// lookupKey translates key and reports whether the catalog knew it.
func lookupKey(t Translate, key string) (string, bool) {
	if t == nil {
		return "", false
	}
	s := t(key)
	return s, s != key && s != ""
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
