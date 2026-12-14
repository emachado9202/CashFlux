// SPDX-License-Identifier: MIT

//go:build js && wasm

package uistate

import "github.com/monstercameron/CashFlux/internal/browserstore"

// aiKeyStore is the legacy browser-store entry used before device credentials.
// LoadAIKey/ClearAIKey remain for one-time migration to cashflux:cred:openai.
const aiKeyStore = "cashflux:openai-key"

// ClearAIKey removes the legacy standalone OpenAI-key entry after migration.
func ClearAIKey() { browserstore.Remove(aiKeyStore) }

// LoadAIKey reads the legacy standalone OpenAI key, or "" if none is stored.
func LoadAIKey() string { return browserstore.GetString(aiKeyStore) }

// aiKeyRememberer saves a key to the device credential store for a provider. The
// app shell registers it (it owns the credential slots); screens call
// RememberDeviceAIKey so a key entered outside Settings is stored the same way.
var aiKeyRememberer func(provider, key string, done func(error))

// SetDeviceAIKeyRememberer registers the function that stores a remembered AI
// key on this device. Called once by the app shell at start-up.
func SetDeviceAIKeyRememberer(fn func(provider, key string, done func(error))) {
	aiKeyRememberer = fn
}

// RememberDeviceAIKey stores key as the provider's remembered device credential,
// exactly as Settings → AI does. done receives the storage result (nil when no
// store is registered, as in tests).
func RememberDeviceAIKey(provider, key string, done func(error)) {
	if aiKeyRememberer == nil {
		if done != nil {
			done(nil)
		}
		return
	}
	aiKeyRememberer(provider, key, done)
}
