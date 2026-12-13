// SPDX-License-Identifier: MIT

package bankfeed

// A bank login's change stream (docs/BANK_FEED_PLAID.md): every item holds
// what changed since the item before it (Seq 1, 2, 3 …), or the login's whole
// current history (Full). A device must apply a login's items in order and
// never skip one, so it keeps the Seq it last applied and decides each item
// against it.

// StreamPosition is how far the household has applied one login's stream.
// Known is false before its first item was applied.
type StreamPosition struct {
	Seq   int64
	Known bool
}

// StreamAction is what a device does with one item of a login's stream.
type StreamAction int

const (
	// StreamApply applies the item; the stream is then at its Seq.
	StreamApply StreamAction = iota
	// StreamSkip leaves the item out: it was applied already, so it is only
	// acknowledged.
	StreamSkip
	// StreamGap applies nothing: an earlier item never reached this household,
	// so the login's whole history must be fetched again as a Full item.
	StreamGap
)

// String names the action for logs.
func (a StreamAction) String() string {
	switch a {
	case StreamApply:
		return "apply"
	case StreamSkip:
		return "skip"
	case StreamGap:
		return "gap"
	default:
		return "unknown"
	}
}

// NextStreamAction decides one item at pos.
//
// An item at or before pos was applied already, Full or not: the server's
// seqs only grow, so replaying an older Full item over later changes would
// drop and re-add their rows. A later Full item always applies: it holds the
// whole history and replaces whatever came before. Otherwise the item right
// after pos applies, and any other item, or any change item before the
// stream's first, means one went missing.
func NextStreamAction(pos StreamPosition, seq int64, full bool) StreamAction {
	switch {
	case pos.Known && seq <= pos.Seq:
		return StreamSkip
	case full:
		return StreamApply
	case !pos.Known:
		return StreamGap
	case seq == pos.Seq+1:
		return StreamApply
	default:
		return StreamGap
	}
}

// StreamEntry is one item of a login's stream as PlanStream reads it.
type StreamEntry struct {
	Seq  int64
	Full bool
}

// PlanStream decides every item of one login's stream, in the order given,
// which must be Seq order, starting at pos. Each applied item moves the
// position on. After a gap only a Full item is applied again, since it holds
// everything the missing item did; the change items in between wait for the
// Full item the gap asks for. It returns one action per entry and the
// position after the last applied item.
func PlanStream(pos StreamPosition, entries []StreamEntry) ([]StreamAction, StreamPosition) {
	out := make([]StreamAction, len(entries))
	gap := false
	for i, e := range entries {
		if gap && !e.Full {
			out[i] = StreamGap
			continue
		}
		a := NextStreamAction(pos, e.Seq, e.Full)
		out[i] = a
		switch a {
		case StreamApply:
			pos, gap = StreamPosition{Seq: e.Seq, Known: true}, false
		case StreamGap:
			gap = true
		}
	}
	return out, pos
}
