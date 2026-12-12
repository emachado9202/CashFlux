// SPDX-License-Identifier: MIT

package pullrefresh

import "testing"

type point struct{ x, y float64 }

func TestGesture(t *testing.T) {
	cfg := DefaultConfig()
	tests := []struct {
		name       string
		eligible   bool
		moves      []point
		wantOwned  bool // owned after the last move
		wantView   View // after the last move
		wantReload bool
	}{
		{
			name:     "a long pull down from the top reloads",
			eligible: true,
			moves:    []point{{0, 20}, {0, 200}},
			// Decided at y=20; 180 px more at 0.5 resistance = 90, past the 80 threshold.
			wantOwned: true, wantView: View{Active: true, Pull: 90, Progress: 1, Armed: true}, wantReload: true,
		},
		{
			name:      "a short pull is released without reloading",
			eligible:  true,
			moves:     []point{{0, 20}, {0, 100}},
			wantOwned: true, wantView: View{Active: true, Pull: 40, Progress: 0.5}, wantReload: false,
		},
		{
			name:      "exactly the threshold reloads",
			eligible:  true,
			moves:     []point{{0, 20}, {0, 180}},
			wantOwned: true, wantView: View{Active: true, Pull: 80, Progress: 1, Armed: true}, wantReload: true,
		},
		{
			name:      "the indicator travel is capped",
			eligible:  true,
			moves:     []point{{0, 20}, {0, 900}},
			wantOwned: true, wantView: View{Active: true, Pull: 120, Progress: 1, Armed: true}, wantReload: true,
		},
		{
			name:      "pulling back up below the start disarms it",
			eligible:  true,
			moves:     []point{{0, 20}, {0, 200}, {0, 5}},
			wantOwned: true, wantView: View{Active: true}, wantReload: false,
		},
		{
			name:      "an ineligible touch is ignored (scrolled down or a dialog is open)",
			eligible:  false,
			moves:     []point{{0, 20}, {0, 400}},
			wantOwned: false, wantView: View{}, wantReload: false,
		},
		{
			name:      "an upward move is a scroll, never a pull",
			eligible:  true,
			moves:     []point{{0, -20}, {0, 300}},
			wantOwned: false, wantView: View{}, wantReload: false,
		},
		{
			name:      "a sideways swipe is not a pull",
			eligible:  true,
			moves:     []point{{30, 12}, {30, 300}},
			wantOwned: false, wantView: View{}, wantReload: false,
		},
		{
			name:      "movement within the slop decides nothing yet",
			eligible:  true,
			moves:     []point{{3, 6}},
			wantOwned: false, wantView: View{}, wantReload: false,
		},
		{
			name:      "a tap does not reload",
			eligible:  true,
			moves:     nil,
			wantOwned: false, wantView: View{}, wantReload: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := New(cfg)
			g.Start(0, 0, tt.eligible)
			owned := false
			for _, m := range tt.moves {
				owned = g.Move(m.x, m.y)
			}
			if owned != tt.wantOwned {
				t.Errorf("owned = %v, want %v", owned, tt.wantOwned)
			}
			if got := g.View(); got != tt.wantView {
				t.Errorf("View() = %+v, want %+v", got, tt.wantView)
			}
			if got := g.End(); got != tt.wantReload {
				t.Errorf("End() = %v, want %v", got, tt.wantReload)
			}
			if got := g.View(); got != (View{}) {
				t.Errorf("View() after End = %+v, want idle", got)
			}
		})
	}
}

func TestCancelDropsAnArmedPull(t *testing.T) {
	g := New(DefaultConfig())
	g.Start(0, 0, true)
	g.Move(0, 20)
	g.Move(0, 300)
	if !g.View().Armed {
		t.Fatal("pull should be armed before Cancel")
	}
	g.Cancel()
	if g.End() {
		t.Fatal("End after Cancel reloaded")
	}
}

func TestNewTouchResetsTheLastOne(t *testing.T) {
	g := New(DefaultConfig())
	g.Start(0, 0, true)
	g.Move(0, 20)
	g.Move(0, 300)
	// The browser lost the touchend; the next touch must start clean.
	g.Start(0, 500, false)
	if g.Move(0, 900) || g.View().Active || g.End() {
		t.Fatal("a new ineligible touch inherited the previous pull")
	}
}

func TestArmedEdgeFiresOncePerCrossing(t *testing.T) {
	g := New(DefaultConfig())
	g.Start(0, 0, true)
	// Each step: finger y, then whether ArmedEdge should fire.
	steps := []struct {
		y    float64
		want bool
	}{
		{20, false},  // past the slop, pulling
		{120, false}, // pull 50 of 80
		{200, true},  // pull 90: crosses the threshold
		{230, false}, // still armed: no second tap
		{100, false}, // back below the threshold
		{210, true},  // crosses again: taps again
	}
	for i, s := range steps {
		g.Move(0, s.y)
		if got := g.ArmedEdge(); got != s.want {
			t.Fatalf("step %d (y=%v): ArmedEdge = %v, want %v (view %+v)", i, s.y, got, s.want, g.View())
		}
	}
	g.End()
	g.Start(0, 0, true)
	g.Move(0, 20)
	g.Move(0, 200)
	if !g.ArmedEdge() {
		t.Fatal("a new touch should tap again when it crosses the threshold")
	}
}
