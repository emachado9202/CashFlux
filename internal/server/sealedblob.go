// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/sharing"
)

// sealedBlobMIME is the only type stored for a file: the server cannot know
// what a sealed file holds.
const sealedBlobMIME = "application/octet-stream"

// isSealedBlob reports whether data has one of the two formats in which the app
// seals files: under the App Lock passcode, or under the key of a shared
// household. Only the format can be checked, because the server has no key.
func isSealedBlob(data []byte) bool {
	if sharing.IsSharedEnvelope(data) {
		return true
	}
	_, ok := cryptobox.Parse(data)
	return ok
}
