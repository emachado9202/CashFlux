// SPDX-License-Identifier: MIT

package txntoolbar

import (
	"github.com/monstercameron/CashFlux/internal/txnfilter"
	"sort"
)

// PickerOption is one choice of the bulk bar's person picker.
type PickerOption struct {
	Value, Label string
	Create       bool
}

// SelectionIDs returns a deterministic selection key list. Map membership is
// preserved for legacy callers, including entries whose value is false.
func SelectionIDs(selected map[string]bool) []string {
	ids := make([]string, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Memo retains a pure result for a revision and filter. Callers must include the
// immutable app/workspace and currency identity in the memo's owning lifetime.
type Memo[T any] struct {
	revision int
	filter   txnfilter.Criteria
	value    T
	valid    bool
}

// Get computes once for identical immutable snapshot and filter inputs.
func (c *Memo[T]) Get(revision int, filter txnfilter.Criteria, compute func() T) T {
	if !c.valid || c.revision != revision || c.filter != filter {
		c.value = compute()
		c.revision, c.filter, c.valid = revision, filter, true
	}
	return c.value
}
