// SPDX-License-Identifier: MIT

// Package pullrefresh decides the pull-to-reload gesture: a long pull down from
// the top of the page that reloads the app when released past a threshold.
//
// It is pure: the browser layer feeds it touch positions and whether the page
// may be pulled at all, and draws the indicator from View. Keeping the decision
// here lets every rule (when a pull starts, how far it travels, when it reloads)
// be tested without a browser.
package pullrefresh

import "math"

// Config tunes the gesture. Distances are CSS pixels.
type Config struct {
	// Slop is how far a finger must move before the gesture decides whether it
	// is a pull (mostly downward) or something else (a scroll or a sideways swipe).
	Slop float64
	// Resistance scales finger travel into indicator travel, so the indicator
	// moves slower than the finger, as in native apps.
	Resistance float64
	// Threshold is the indicator travel at which releasing reloads.
	Threshold float64
	// MaxPull caps the indicator travel.
	MaxPull float64
}

// DefaultConfig is a long pull: about 160 px of finger travel past the slop
// arms the reload, so a casual scroll-bounce does not trigger it.
func DefaultConfig() Config {
	return Config{Slop: 10, Resistance: 0.5, Threshold: 80, MaxPull: 120}
}

// View is what the indicator shows.
type View struct {
	// Active is true while a pull is in progress and the indicator is visible.
	Active bool
	// Pull is the indicator travel in pixels, from 0 to Config.MaxPull.
	Pull float64
	// Progress is Pull as a share of the threshold, from 0 to 1.
	Progress float64
	// Armed is true when releasing now would reload.
	Armed bool
}

type phase int

const (
	idle     phase = iota // no touch, or a touch the gesture ignores
	deciding              // a touch that may still become a pull
	pulling               // a pull the gesture owns
)

// Gesture follows one touch at a time. The zero value is not ready: use New.
type Gesture struct {
	cfg            Config
	phase          phase
	startX, startY float64
	pull           float64
	armedSeen      bool // whether ArmedEdge has already reported this arming
}

// New returns an idle gesture using cfg.
func New(cfg Config) *Gesture {
	return &Gesture{cfg: cfg}
}

// Start begins following a touch at (x, y). eligible says whether a pull may
// start here: the page is scrolled to the top, one finger is down, and no
// dialog or panel is open. An ineligible touch is ignored until it ends.
func (g *Gesture) Start(x, y float64, eligible bool) {
	g.pull = 0
	g.armedSeen = false
	if !eligible {
		g.phase = idle
		return
	}
	g.phase = deciding
	g.startX, g.startY = x, y
}

// Move updates the touch position. It reports whether the gesture owns the
// touch, in which case the browser layer must stop the page from scrolling or
// bouncing (preventDefault).
func (g *Gesture) Move(x, y float64) (owned bool) {
	dx, dy := x-g.startX, y-g.startY
	switch g.phase {
	case idle:
		return false
	case deciding:
		if math.Abs(dx) < g.cfg.Slop && math.Abs(dy) < g.cfg.Slop {
			return false
		}
		// Only a mostly-downward move is a pull. Anything else is a scroll or
		// a swipe, which the page keeps for the rest of this touch.
		if dy <= 0 || math.Abs(dx) >= dy {
			g.phase = idle
			return false
		}
		g.phase = pulling
		// Measure from where the decision was made, so the indicator does
		// not jump by the slop distance.
		g.startY = y
		dy = 0
	}
	g.pull = math.Min(g.cfg.MaxPull, math.Max(0, dy*g.cfg.Resistance))
	return true
}

// End finishes the touch and reports whether to reload: true only when the
// pull was released at or past the threshold.
func (g *Gesture) End() (reload bool) {
	reload = g.phase == pulling && g.pull >= g.cfg.Threshold
	g.Cancel()
	return reload
}

// Cancel drops the touch without reloading, for example when a second finger
// lands or the browser cancels the touch.
func (g *Gesture) Cancel() {
	g.phase = idle
	g.pull = 0
	g.armedSeen = false
}

// ArmedEdge reports true exactly once each time the pull crosses into the
// armed zone, which is the moment a native app gives its haptic tap. Pulling
// back below the threshold rearms it, so crossing again taps again.
func (g *Gesture) ArmedEdge() bool {
	armed := g.View().Armed
	edge := armed && !g.armedSeen
	g.armedSeen = armed
	return edge
}

// View describes the indicator for the current state.
func (g *Gesture) View() View {
	if g.phase != pulling {
		return View{}
	}
	progress := 1.0
	if g.cfg.Threshold > 0 {
		progress = math.Min(1, g.pull/g.cfg.Threshold)
	}
	return View{Active: true, Pull: g.pull, Progress: progress, Armed: g.pull >= g.cfg.Threshold}
}
