// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import "syscall/js"

// In the installed app (display-mode standalone, or iOS's navigator.standalone)
// the page must not pinch-zoom, as a native app would not. Focus zoom and
// double-tap zoom are already off on touch screens through the stylesheet
// (styles.registerRulesNativeFeel); this covers pinch:
//   - Android honours maximum-scale and user-scalable in the viewport tag.
//   - iOS ignores them since iOS 10, but its proprietary gesture events can be
//     cancelled, which stops the pinch.
//
// In a browser tab pinch zoom stays available, for readers who rely on it.

const standaloneViewport = "width=device-width, initial-scale=1.0, maximum-scale=1.0, user-scalable=no"

var nativeZoomListeners []js.Func

func init() { wireNativeZoom() }

func wireNativeZoom() {
	if !installedApp() {
		return
	}
	doc := js.Global().Get("document")
	if meta := doc.Call("querySelector", `meta[name="viewport"]`); meta.Truthy() {
		meta.Call("setAttribute", "content", standaloneViewport)
	}
	cancel := js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 && args[0].Get("cancelable").Truthy() {
			args[0].Call("preventDefault")
		}
		return nil
	})
	nativeZoomListeners = append(nativeZoomListeners, cancel)
	for _, event := range []string{"gesturestart", "gesturechange", "gestureend"} {
		doc.Call("addEventListener", event, cancel, map[string]any{"passive": false})
	}
}

// installedApp reports whether CashFlux runs as an installed app rather than
// in a browser tab.
func installedApp() bool {
	win := js.Global()
	if nav := win.Get("navigator"); nav.Truthy() && nav.Get("standalone").Truthy() {
		return true
	}
	if win.Get("matchMedia").Type() != js.TypeFunction {
		return false
	}
	for _, mode := range []string{"standalone", "fullscreen", "minimal-ui"} {
		if win.Call("matchMedia", "(display-mode: "+mode+")").Get("matches").Truthy() {
			return true
		}
	}
	return false
}
