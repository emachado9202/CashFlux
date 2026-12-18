// SPDX-License-Identifier: MIT

package ui

import "testing"

func TestMeasuredRowHeight(t *testing.T) {
	tests := []struct {
		name     string
		heights  []float64
		declared int
		current  int
		want     int
		adopt    bool
	}{
		{name: "phone cards are taller than declared", heights: []float64{92.4, 92.4, 110.2, 92.4}, declared: 52, current: 52, want: 97, adopt: true},
		{name: "rows match the declared height", heights: []float64{52, 52, 52}, declared: 52, current: 52, want: 52, adopt: false},
		{name: "shorter rows keep the declared height", heights: []float64{44, 44}, declared: 52, current: 52, want: 52, adopt: false},
		{name: "a one-pixel drift is kept", heights: []float64{98, 98}, declared: 52, current: 97, want: 98, adopt: false},
		{name: "a two-pixel drift is adopted", heights: []float64{54, 54}, declared: 52, current: 52, want: 54, adopt: true},
		{name: "a wider screen returns to the declared height", heights: []float64{44, 44}, declared: 52, current: 97, want: 52, adopt: true},
		{name: "rows not laid out are ignored", heights: []float64{0, 92, 0}, declared: 52, current: 52, want: 92, adopt: true},
		{name: "nothing rendered keeps current", heights: nil, declared: 52, current: 97, want: 97, adopt: false},
		{name: "only zero heights keep current", heights: []float64{0, 0}, declared: 52, current: 52, want: 52, adopt: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, adopt := measuredRowHeight(tt.heights, tt.declared, tt.current)
			if got != tt.want || adopt != tt.adopt {
				t.Fatalf("measuredRowHeight(%v, %d, %d) = %d, %v; want %d, %v", tt.heights, tt.declared, tt.current, got, adopt, tt.want, tt.adopt)
			}
		})
	}
}

func TestVirtualWindowAt(t *testing.T) {
	tests := []struct {
		name     string
		pixelsIn float64
		viewH    float64
		rowH     int
		want     vWindow
	}{
		{name: "top of the list", pixelsIn: 0, viewH: 700, rowH: 52, want: vWindow{first: 0, count: 15}},
		{name: "scrolled with phone cards", pixelsIn: 60000, viewH: 700, rowH: 92, want: vWindow{first: 652, count: 9}},
		{name: "above the list", pixelsIn: -40, viewH: 520, rowH: 52, want: vWindow{first: 0, count: 11}},
		{name: "zero row height does not divide by zero", pixelsIn: 10, viewH: 2, rowH: 0, want: vWindow{first: 10, count: 3}},
		{name: "negative viewport", pixelsIn: 104, viewH: -1, rowH: 52, want: vWindow{first: 2, count: 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := virtualWindowAt(tt.pixelsIn, tt.viewH, tt.rowH); got != tt.want {
				t.Fatalf("virtualWindowAt(%v, %v, %d) = %+v, want %+v", tt.pixelsIn, tt.viewH, tt.rowH, got, tt.want)
			}
		})
	}
}
