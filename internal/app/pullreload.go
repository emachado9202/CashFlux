// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"fmt"
	"math"
	"syscall/js"

	"github.com/monstercameron/CashFlux/internal/pullrefresh"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// Pull to reload: a long pull down from the top of the page reloads the app,
// the way native apps refresh. The decision (when a pull starts, how far the
// indicator travels, when releasing reloads) is the pure pullrefresh package;
// this file is the touch and DOM glue. Like the update banner, the indicator is
// built by direct DOM work so it works on every screen and survives re-renders.

const pullReloadID = "cf-pull-reload"

// pullBlockers are the open surfaces a pull must not reload from: a dialog or
// side panel (a form there would lose what was typed) and an open picker list.
const pullBlockers = `[aria-modal="true"], [role="dialog"], [role="alertdialog"], .flip-backdrop.show, [role="listbox"][id$="-listbox"]`

// pullIndicatorSize is the indicator's diameter in px. It rests above the top
// edge and slides down with the pull.
const pullIndicatorSize = 40

var pullState struct {
	gesture   *pullrefresh.Gesture
	listeners []js.Func
	label     string // the indicator's last announced text
	reloading bool
}

func init() { wirePullReload() }

// wirePullReload attaches the touch listeners. Pointer devices without touch
// never fire them, so the desktop is untouched.
func wirePullReload() {
	doc := js.Global().Get("document")
	if !doc.Truthy() {
		return
	}
	pullState.gesture = pullrefresh.New(pullrefresh.DefaultConfig())
	listen := func(event string, passive bool, fn func(js.Value)) {
		cb := js.FuncOf(func(_ js.Value, args []js.Value) any {
			if len(args) > 0 {
				fn(args[0])
			}
			return nil
		})
		pullState.listeners = append(pullState.listeners, cb)
		doc.Call("addEventListener", event, cb, map[string]any{"passive": passive, "capture": true})
	}
	listen("touchstart", true, onPullStart)
	// Not passive: while the gesture owns the touch it stops the page from
	// scrolling and the browser from bouncing or running its own refresh.
	listen("touchmove", false, onPullMove)
	listen("touchend", true, func(js.Value) { onPullEnd() })
	listen("touchcancel", true, func(js.Value) { onPullCancel() })
}

func onPullStart(event js.Value) {
	if pullState.reloading {
		return
	}
	touches := event.Get("touches")
	if touches.Get("length").Int() != 1 {
		onPullCancel()
		return
	}
	touch := touches.Index(0)
	pullState.gesture.Start(touch.Get("clientX").Float(), touch.Get("clientY").Float(), pullEligible(event.Get("target")))
}

func onPullMove(event js.Value) {
	touches := event.Get("touches")
	if touches.Get("length").Int() != 1 {
		onPullCancel()
		return
	}
	touch := touches.Index(0)
	if !pullState.gesture.Move(touch.Get("clientX").Float(), touch.Get("clientY").Float()) {
		return
	}
	if event.Get("cancelable").Truthy() {
		event.Call("preventDefault")
	}
	if pullState.gesture.ArmedEdge() {
		hapticTap()
	}
	drawPullIndicator(pullState.gesture.View())
}

func onPullEnd() {
	if !pullState.gesture.End() {
		hidePullIndicator()
		return
	}
	pullState.reloading = true
	showPullReloading()
	requestPullReload(func() {
		pullState.reloading = false
		hidePullIndicator()
	})
}

func onPullCancel() {
	pullState.gesture.Cancel()
	hidePullIndicator()
}

// requestPullReload reloads the app. A waiting update goes through the banner's
// flow, which activates the new version; otherwise a plain reload is enough.
// Either way, unsaved local changes are confirmed first; cancelled runs when
// the reader declines.
func requestPullReload(cancelled func()) {
	confirmReloadIfBusy(func() {
		// Let the spinner show for a moment, as a native refresh does, so the
		// reload reads as the answer to the pull rather than a sudden flash.
		afterDelay(pullReloadHoldMS, func() {
			if swUpdateWaiting() {
				applySWUpdate()
				return
			}
			reloadPageForUpdate()
		})
	}, cancelled)
}

// pullReloadHoldMS is how long the spinner shows before the page reloads.
const pullReloadHoldMS = 350

// afterDelay runs fn once after ms milliseconds on the browser's event loop.
func afterDelay(ms int, fn func()) {
	var cb js.Func
	cb = js.FuncOf(func(js.Value, []js.Value) any {
		cb.Release()
		fn()
		return nil
	})
	js.Global().Call("setTimeout", cb, ms)
}

// swUpdateWaiting reports whether a newer version is ready to take over.
func swUpdateWaiting() bool {
	if swBannerElement().Truthy() {
		return true
	}
	reg := js.Global().Get("__cashfluxSWRegistration")
	return reg.Truthy() && reg.Get("waiting").Truthy()
}

// pullEligible reports whether a touch on target may start a pull: nothing it
// sits in is scrolled down, no dialog, panel or picker list is open, and no
// text field has focus (its keyboard and its text would be lost).
func pullEligible(target js.Value) bool {
	doc := js.Global().Get("document")
	if se := doc.Get("scrollingElement"); se.Truthy() && se.Get("scrollTop").Float() > 0 {
		return false
	}
	if main := doc.Call("getElementById", "main"); main.Truthy() && main.Get("scrollTop").Float() > 0 {
		return false
	}
	for el := target; el.Truthy() && el.Get("nodeType").Int() == 1; el = el.Get("parentElement") {
		if el.Get("scrollTop").Float() > 0 {
			return false
		}
	}
	if doc.Call("querySelector", pullBlockers).Truthy() {
		return false
	}
	return !isEditable(doc.Get("activeElement"))
}

func isEditable(el js.Value) bool {
	if !el.Truthy() {
		return false
	}
	if el.Get("isContentEditable").Truthy() {
		return true
	}
	switch el.Get("tagName").String() {
	case "TEXTAREA", "SELECT":
		return true
	case "INPUT":
		switch el.Get("type").String() {
		case "button", "submit", "reset", "checkbox", "radio", "range", "color", "file", "image":
			return false
		}
		return true
	}
	return false
}

// pullIndicator returns the indicator, creating it on first use.
func pullIndicator() js.Value {
	doc := js.Global().Get("document")
	if el := doc.Call("getElementById", pullReloadID); el.Truthy() {
		return el
	}
	body := doc.Get("body")
	if !body.Truthy() {
		return js.Null()
	}
	el := doc.Call("createElement", "div")
	el.Set("id", pullReloadID)
	el.Call("setAttribute", "role", "status")
	el.Call("setAttribute", "aria-live", "polite")
	el.Set("style", fmt.Sprintf("position:fixed;z-index:var(--z-banner, 9000);left:50%%;top:calc(env(safe-area-inset-top, 0px) - %dpx);"+
		"width:%dpx;height:%dpx;margin-left:-%dpx;border-radius:50%%;display:none;align-items:center;justify-content:center;"+
		"background:var(--bg-card);border:1px solid var(--border);box-shadow:0 4px 14px #0004;color:var(--text-dim);pointer-events:none;will-change:transform",
		pullIndicatorSize, pullIndicatorSize, pullIndicatorSize, pullIndicatorSize/2))
	// A progress ring and an arrow. The ring fills as the pull nears the
	// threshold; the arrow turns to point up once releasing would reload.
	el.Set("innerHTML", `<svg width="28" height="28" viewBox="0 0 28 28" aria-hidden="true" style="overflow:visible">`+
		`<circle cx="14" cy="14" r="11" fill="none" stroke="var(--border)" stroke-width="2.5"/>`+
		`<circle class="cf-pull-ring" cx="14" cy="14" r="11" fill="none" stroke="var(--accent)" stroke-width="2.5" stroke-linecap="round" `+
		`stroke-dasharray="69.115" stroke-dashoffset="69.115" transform="rotate(-90 14 14)"/>`+
		`<path class="cf-pull-arrow" d="M14 8v12M9 15l5 5 5-5" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"/>`+
		`</svg><span class="cf-pull-label" style="position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap"></span>`)
	body.Call("appendChild", el)
	return el
}

// drawPullIndicator moves and fills the indicator to match view.
func drawPullIndicator(view pullrefresh.View) {
	el := pullIndicator()
	if !el.Truthy() {
		return
	}
	style := el.Get("style")
	style.Set("display", "flex")
	style.Set("transition", "none")
	// Rest fully hidden above the edge, then travel with the pull.
	style.Set("transform", fmt.Sprintf("translateY(%.1fpx)", view.Pull+8))
	style.Set("opacity", fmt.Sprintf("%.2f", math.Min(1, 0.35+view.Progress)))
	if ring := el.Call("querySelector", ".cf-pull-ring"); ring.Truthy() {
		ring.Call("setAttribute", "stroke-dashoffset", fmt.Sprintf("%.2f", 69.115*(1-view.Progress)))
	}
	if arrow := el.Call("querySelector", ".cf-pull-arrow"); arrow.Truthy() {
		turn := 0.0
		if view.Armed {
			turn = 180
		}
		arrow.Call("setAttribute", "transform", fmt.Sprintf("rotate(%.0f 14 14)", turn))
	}
	if view.Armed {
		style.Set("color", "var(--accent)")
		setPullLabel(el, uistate.T("pullReload.release"))
	} else {
		style.Set("color", "var(--text-dim)")
		setPullLabel(el, uistate.T("pullReload.pull"))
	}
}

// showPullReloading holds the indicator in place, spinning, while the app reloads.
func showPullReloading() {
	el := pullIndicator()
	if !el.Truthy() {
		return
	}
	style := el.Get("style")
	style.Set("opacity", "1")
	style.Set("color", "var(--accent)")
	if ring := el.Call("querySelector", ".cf-pull-ring"); ring.Truthy() {
		ring.Call("setAttribute", "stroke-dashoffset", "48")
		if !prefersReducedMotion() {
			ring.Call("animate", []any{
				map[string]any{"transform": "rotate(0deg)"},
				map[string]any{"transform": "rotate(360deg)"},
			}, map[string]any{"duration": 800, "iterations": js.Global().Get("Infinity")})
			ring.Get("style").Set("transformOrigin", "14px 14px")
			ring.Get("style").Set("transformBox", "view-box")
		}
	}
	if arrow := el.Call("querySelector", ".cf-pull-arrow"); arrow.Truthy() {
		arrow.Call("setAttribute", "opacity", "0")
	}
	setPullLabel(el, uistate.T("pullReload.reloading"))
}

// hidePullIndicator slides the indicator back up and out of sight.
func hidePullIndicator() {
	el := js.Global().Get("document").Call("getElementById", pullReloadID)
	if !el.Truthy() {
		return
	}
	style := el.Get("style")
	if prefersReducedMotion() {
		style.Set("transition", "none")
	} else {
		style.Set("transition", "transform 180ms ease-out, opacity 180ms ease-out")
	}
	style.Set("transform", "translateY(0px)")
	style.Set("opacity", "0")
	pullState.label = ""
	if label := el.Call("querySelector", ".cf-pull-label"); label.Truthy() {
		label.Set("textContent", "")
	}
}

// setPullLabel announces text to screen readers when it changes.
func setPullLabel(el js.Value, text string) {
	if pullState.label == text {
		return
	}
	pullState.label = text
	if label := el.Call("querySelector", ".cf-pull-label"); label.Truthy() {
		label.Set("textContent", text)
	}
}

func prefersReducedMotion() bool {
	mm := js.Global().Get("matchMedia")
	if mm.Type() != js.TypeFunction {
		return false
	}
	return js.Global().Call("matchMedia", "(prefers-reduced-motion: reduce)").Get("matches").Truthy()
}
