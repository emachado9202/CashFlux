// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"errors"
	"syscall/js"
)

// appLockTriesName is outside the "cashflux:" names that the encrypted storage takes over, because the
// lock screen may need it while that is closed.
const appLockTriesName = "cf.applockTries"

// browserLockTries keeps the wrong tries for all windows, readable without the passcode. Somebody who
// can change what the browser stores can also change them.
type browserLockTries struct{}

// Tries returns the text that KeepTries kept, or "".
func (browserLockTries) Tries() (raw string) {
	defer func() { _ = recover() }() // a browser can forbid it
	if value := js.Global().Get("localStorage").Call("getItem", appLockTriesName); value.Type() == js.TypeString {
		return value.String()
	}
	return ""
}

// KeepTries keeps the text for the next page, and removes it when it is empty.
func (browserLockTries) KeepTries(raw string) (err error) {
	defer func() {
		if refused := recover(); refused != nil {
			err = errors.New("app lock: the browser keeps nothing")
		}
	}()
	if raw == "" {
		js.Global().Get("localStorage").Call("removeItem", appLockTriesName)
		return nil
	}
	js.Global().Get("localStorage").Call("setItem", appLockTriesName, raw)
	return nil
}
