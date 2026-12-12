// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import "syscall/js"

// hapticTap gives a short, light tap, like the one a native app gives when a
// pull-to-refresh passes the point of no return. It is best effort and silent
// when the device or browser offers no way to do it:
//   - Android and other browsers with the Vibration API get a 10 ms buzz.
//   - Safari has no Vibration API. On iOS 17.4 to 26.4 it taps when a switch
//     checkbox toggles, so a hidden one is toggled through its label. Apple
//     closed this in iOS 26.5; there it does nothing.
func hapticTap() {
	nav := js.Global().Get("navigator")
	if nav.Truthy() && nav.Get("vibrate").Type() == js.TypeFunction {
		nav.Call("vibrate", 10)
		return
	}
	doc := js.Global().Get("document")
	body := doc.Get("body")
	if !body.Truthy() {
		return
	}
	label := doc.Call("createElement", "label")
	label.Call("setAttribute", "aria-hidden", "true")
	label.Get("style").Set("cssText", "position:fixed;left:-9999px;top:0;opacity:0;pointer-events:none;")
	input := doc.Call("createElement", "input")
	input.Set("type", "checkbox")
	input.Call("setAttribute", "switch", "")
	input.Set("tabIndex", -1)
	label.Call("appendChild", input)
	body.Call("appendChild", label)
	label.Call("click")
	label.Call("remove")
}
