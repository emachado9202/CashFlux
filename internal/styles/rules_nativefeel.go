// SPDX-License-Identifier: MIT

package styles

// nativeFieldSelector matches the controls a reader types into or picks from.
// Checkboxes, radios, sliders and colour or file inputs never zoom.
const nativeFieldSelector = `input:not([type="checkbox"]):not([type="radio"]):not([type="range"]):not([type="color"]):not([type="file"]), select, textarea, [contenteditable="true"]`

// registerRulesNativeFeel keeps the app from zooming on touch screens, so the
// installed app feels native:
//   - iOS zooms the whole page into any focused field whose text is under
//     16px. On touch screens fields use --font-size-input, never under 16px
//     (important, because many field rules set smaller sizes with more
//     specific selectors).
//   - touch-action: manipulation turns off double-tap zoom (and the tap delay
//     that waits for it) while keeping scrolling and pinch.
//   - text-size-adjust stops iOS enlarging text when the phone turns sideways.
//
// Pinch zoom in the installed app is handled by internal/app/nativezoom.go.
func registerRulesNativeFeel() {
	ruleMedia("(pointer: coarse)", nativeFieldSelector,
		prop("font-size", fontSizeInput+" !important"),
	)
	rule("*", prop("touch-action", "manipulation"))
	rule("html",
		prop("-webkit-text-size-adjust", "100%"),
		prop("text-size-adjust", "100%"),
	)
}
