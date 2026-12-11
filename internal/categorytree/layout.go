// SPDX-License-Identifier: MIT

package categorytree

import (
	"github.com/monstercameron/CashFlux/internal/catname"
	"github.com/monstercameron/CashFlux/internal/domain"
)

// Row is one category laid out in a tree-shaped list: its depth, its parents'
// path ("Auto > Car", "" for a top-level category) and whether it is listed
// only to hold offered sub-categories (Context) rather than to be chosen.
type Row struct {
	Category domain.Category
	Depth    int
	Parents  string
	Context  bool
}

// Layout lays offered out as the tree of all, for any list that picks
// categories.
//
// all is every category in the household: it supplies the parents, so a
// sub-category keeps its place and its parents' path even when only some
// categories are offered. offered nil offers all. A parent that is not offered
// but has offered sub-categories is listed as a Context row, so the
// sub-categories still sit under it. Siblings are in natural A to Z order
// (catname.Less), parents before their children; a category caught in a parent
// cycle is dropped, and one whose parent is missing is a top-level row.
func Layout(all, offered []domain.Category) []Row {
	byID := make(map[string]domain.Category, len(all))
	for _, c := range all {
		byID[c.ID] = c
	}
	if offered == nil {
		offered = all
	}
	want := make(map[string]bool, len(offered))
	shown := make(map[string]bool, len(offered))
	for _, c := range offered {
		if _, ok := byID[c.ID]; !ok {
			// Not in the household set: list it as a top-level row of its own.
			byID[c.ID] = c
			all = append(all, c)
		}
		want[c.ID] = true
		shown[c.ID] = true
		// Mark its parents so the sub-category sits under them. seen stops a
		// cycle in bad data from looping.
		seen := map[string]bool{c.ID: true}
		for id := c.ParentID; id != "" && !seen[id]; {
			seen[id] = true
			p, ok := byID[id]
			if !ok {
				break
			}
			shown[id] = true
			id = p.ParentID
		}
	}
	out := make([]Row, 0, len(shown))
	for _, f := range Flatten(all) {
		c := f.Category
		if !shown[c.ID] {
			continue
		}
		row := Row{Category: c, Depth: f.Depth, Context: !want[c.ID]}
		if f.Depth > 0 {
			if p, ok := byID[c.ParentID]; ok {
				row.Parents = catname.Path(all, p)
			}
		}
		out = append(out, row)
	}
	return out
}
