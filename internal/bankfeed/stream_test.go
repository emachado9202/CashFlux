// SPDX-License-Identifier: MIT

package bankfeed

import (
	"reflect"
	"testing"
)

func TestNextStreamAction(t *testing.T) {
	at := func(seq int64) StreamPosition { return StreamPosition{Seq: seq, Known: true} }
	cases := []struct {
		name string
		pos  StreamPosition
		seq  int64
		full bool
		want StreamAction
	}{
		{"the first item ever is full", StreamPosition{}, 1, true, StreamApply},
		{"the first item ever is a change: one went missing", StreamPosition{}, 1, false, StreamGap},
		{"the next item applies", at(4), 5, false, StreamApply},
		{"the item just applied is skipped", at(4), 4, false, StreamSkip},
		{"an older item is skipped", at(4), 2, false, StreamSkip},
		{"an item after a missing one is a gap", at(4), 6, false, StreamGap},
		{"a full item always applies", at(4), 9, true, StreamApply},
		{"a full item already applied is skipped", at(4), 4, true, StreamSkip},
		{"an older full item is skipped", at(4), 1, true, StreamSkip},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := NextStreamAction(c.pos, c.seq, c.full); got != c.want {
				t.Fatalf("NextStreamAction(%+v, %d, %v) = %v, want %v", c.pos, c.seq, c.full, got, c.want)
			}
		})
	}
}

func TestPlanStream(t *testing.T) {
	cases := []struct {
		name    string
		pos     StreamPosition
		entries []StreamEntry
		want    []StreamAction
		wantPos StreamPosition
	}{
		{name: "in order from a full item", entries: []StreamEntry{{1, true}, {2, false}, {3, false}},
			want: []StreamAction{StreamApply, StreamApply, StreamApply}, wantPos: StreamPosition{3, true}},
		{name: "applied items are skipped, the rest applies", pos: StreamPosition{2, true}, entries: []StreamEntry{{2, false}, {3, false}},
			want: []StreamAction{StreamSkip, StreamApply}, wantPos: StreamPosition{3, true}},
		{name: "everything after a gap waits", pos: StreamPosition{2, true}, entries: []StreamEntry{{4, false}, {5, false}},
			want: []StreamAction{StreamGap, StreamGap}, wantPos: StreamPosition{2, true}},
		{name: "no position and no full item is a gap", entries: []StreamEntry{{7, false}, {8, false}},
			want: []StreamAction{StreamGap, StreamGap}, wantPos: StreamPosition{}},
		{name: "a full item after a gap resets the stream", pos: StreamPosition{2, true}, entries: []StreamEntry{{4, false}, {9, true}, {10, false}},
			want: []StreamAction{StreamGap, StreamApply, StreamApply}, wantPos: StreamPosition{10, true}},
		{name: "a full item already applied is skipped, the change after it applies", pos: StreamPosition{2, true},
			entries: []StreamEntry{{1, true}, {2, false}, {3, false}},
			want:    []StreamAction{StreamSkip, StreamSkip, StreamApply}, wantPos: StreamPosition{3, true}},
		{name: "nothing waiting", pos: StreamPosition{2, true}, want: []StreamAction{}, wantPos: StreamPosition{2, true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, pos := PlanStream(c.pos, c.entries)
			if !reflect.DeepEqual(got, c.want) || pos != c.wantPos {
				t.Fatalf("PlanStream = %v, %+v; want %v, %+v", got, pos, c.want, c.wantPos)
			}
		})
	}
}
