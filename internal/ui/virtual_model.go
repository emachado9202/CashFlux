// SPDX-License-Identifier: MIT

package ui

import "math"

// vWindow is the currently-rendered row window: first visible row index + how many
// rows fit the viewport. Stored in state and updated from the scroll handler.
type vWindow struct {
	first int
	count int
}

// rowHeightTolerance is how far, in px, the measured row height may drift from
// the one in use before the window adopts it. Rows whose text wraps differently
// shift the average by a pixel or so; re-laying out the spacers for that would
// only move the list under the reader.
const rowHeightTolerance = 2

// measuredRowHeight returns the row height a windowed body should use, given
// the heights its rendered rows have, the height the table declares and the
// height in use, and whether that differs enough from current to adopt.
//
// A layout can make rows taller than declared: on a phone each ledger row is
// a two-line card. Spacers sized with the declared height then put the
// rendered rows far from where the scroll position says they are. Rows are
// never assumed shorter than declared, so a table whose rows fit keeps its
// declared height and every caller that scrolls by it stays in step. Rows of
// zero height (not laid out) are ignored.
func measuredRowHeight(heights []float64, declared, current int) (int, bool) {
	sum, n := 0.0, 0
	for _, h := range heights {
		if h > 0 {
			sum += h
			n++
		}
	}
	if n == 0 {
		return current, false
	}
	h := max(int(math.Round(sum/float64(n))), declared)
	diff := h - current
	if diff < 0 {
		diff = -diff
	}
	return h, diff >= rowHeightTolerance
}

// virtualWindowAt returns the rows near the viewport for a list scrolled
// pixelsIn px past its top, in a viewport viewH px tall, with rows rowH px tall.
func virtualWindowAt(pixelsIn, viewH float64, rowH int) vWindow {
	if rowH <= 0 {
		rowH = 1
	}
	if pixelsIn < 0 {
		pixelsIn = 0
	}
	if viewH < 0 {
		viewH = 0
	}
	return vWindow{
		first: int(pixelsIn) / rowH,
		count: int(math.Ceil(viewH/float64(rowH))) + 1,
	}
}
