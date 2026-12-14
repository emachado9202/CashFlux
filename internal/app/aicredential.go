// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"errors"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/aicred"
	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/browserstore"
	"github.com/monstercameron/CashFlux/internal/cryptobox"
	"github.com/monstercameron/CashFlux/internal/store"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

// The device-local AI credential records, one per provider. Both are handled by
// the same code (aiCredentialSlot), so the Claude key gets exactly the storage,
// App Lock encryption and migration treatment the OpenAI key does.
var (
	aiCredentialStoreKey        = aicred.StoreKey(aicred.ProviderOpenAI)
	anthropicCredentialStoreKey = aicred.StoreKey(aicred.ProviderAnthropic)
)

func init() {
	// Keys entered outside Settings (the importer's inline key form) are stored
	// through the same slot, so they persist and are encrypted like any other.
	uistate.SetDeviceAIKeyRememberer(func(provider, key string, done func(error)) {
		slot := openAICredential
		if provider == aicred.ProviderAnthropic {
			slot = anthropicCredential
		}
		slot.cancelQueuedSave()
		slot.save(key, true, func(err error) {
			if err == nil {
				persistRememberPreference(true)
			}
			if done != nil {
				done(err)
			}
		})
	})
}

var errAICredentialChangedDuringMigration = errors.New("AI device credential changed during App Lock migration")

// aiCredentialSlot is one provider's device credential: where it is stored, how
// it maps onto Settings, and its own save debounce and write revision — so saving
// one provider's key can never cancel or overtake a save of the other's.
type aiCredentialSlot struct {
	provider string
	storeKey string
	label    string
	get      func(store.Settings) string
	set      func(*store.Settings, string)
	timer    *time.Timer
	revision uint64
}

var (
	openAICredential = &aiCredentialSlot{
		provider: aicred.ProviderOpenAI, storeKey: aiCredentialStoreKey, label: "OpenAI",
		get: func(s store.Settings) string { return s.OpenAIKey },
		set: func(s *store.Settings, k string) { s.OpenAIKey = k },
	}
	anthropicCredential = &aiCredentialSlot{
		provider: aicred.ProviderAnthropic, storeKey: anthropicCredentialStoreKey, label: "Claude",
		get: func(s store.Settings) string { return s.AnthropicKey },
		set: func(s *store.Settings, k string) { s.AnthropicKey = k },
	}
	// aiCredentialSlots is every provider's slot, for rekeying and hydration.
	aiCredentialSlots = []*aiCredentialSlot{openAICredential, anthropicCredential}
)

// queueSave debounces a save of this provider's key while it is being typed.
func (c *aiCredentialSlot) queueSave(key string, remember bool, done func(error)) {
	if c.timer != nil {
		c.timer.Stop()
	}
	c.timer = time.AfterFunc(350*time.Millisecond, func() {
		c.save(key, remember, func(err error) {
			if err != nil && appstate.Default != nil {
				appstate.Default.Log().Error("save AI device credential failed", "provider", c.provider, "err", err)
			}
			if done != nil {
				done(err)
			}
		})
	})
}

// cancelQueuedSave drops a pending debounced save.
func (c *aiCredentialSlot) cancelQueuedSave() {
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
}

// save stores the BYO key outside all dataset-scoped state. A remembered key is
// written only after strict IndexedDB durability succeeds.
func (c *aiCredentialSlot) save(key string, remember bool, done func(error)) {
	passcode := ""
	if datasetEncryptionActive() {
		passcode = activePasscode
	}
	c.saveForPasscode(key, remember, passcode, done)
}

// saveForPasscode writes the credential in the requested at-rest mode. An empty
// passcode means plaintext mode; callers changing App Lock use this before
// dropping the old passcode or acknowledging the new setting.
func (c *aiCredentialSlot) saveForPasscode(key string, remember bool, passcode string, done func(error)) {
	c.revision++
	revision := c.revision
	key = strings.TrimSpace(key)
	if !aicred.ShouldPersist(remember, key) {
		browserstore.RemoveDurable(c.storeKey, done)
		return
	}
	finish := func(err error) {
		if done != nil {
			done(err)
		}
	}
	write := func(plainKey, envelope string) {
		if revision != c.revision {
			return
		}
		record, err := aicred.NewFor(c.provider, plainKey, envelope, true)
		if err != nil {
			finish(err)
			return
		}
		data, err := aicred.Marshal(record)
		if err != nil {
			finish(err)
			return
		}
		browserstore.SetDurable(c.storeKey, string(data), done)
	}
	if passcode != "" {
		encryptDataset([]byte(key), passcode, func(envelope []byte, err error) {
			if revision != c.revision {
				return
			}
			if err != nil {
				finish(err)
				return
			}
			if _, ok := cryptobox.Parse(envelope); !ok {
				finish(errSyncEncryptEmpty)
				return
			}
			write("", string(envelope))
		})
		return
	}
	write(key, "")
}

// migrateAICredentialAtRest changes every provider's device-local credential to
// the requested App Lock mode, one after the other, reporting the first failure.
// Existing ciphertext is decrypted only with the old passcode, and each
// replacement is complete only after durable storage.
func migrateAICredentialAtRest(oldPasscode, newPasscode string, done func(error)) {
	var step func(i int)
	step = func(i int) {
		if i >= len(aiCredentialSlots) {
			if done != nil {
				done(nil)
			}
			return
		}
		aiCredentialSlots[i].migrateAtRest(oldPasscode, newPasscode, func(err error) {
			if err != nil {
				if done != nil {
					done(err)
				}
				return
			}
			step(i + 1)
		})
	}
	step(0)
}

func (c *aiCredentialSlot) migrateAtRest(oldPasscode, newPasscode string, done func(error)) {
	c.revision++
	revision := c.revision
	finish := func(err error) {
		if done != nil {
			done(err)
		}
	}
	raw := strings.TrimSpace(browserstore.GetString(c.storeKey))
	if raw == "" {
		finish(nil)
		return
	}
	record, err := aicred.Parse([]byte(raw))
	if err != nil {
		finish(err)
		return
	}
	if record.Envelope == "" && newPasscode == "" {
		finish(nil)
		return
	}
	persist := func(key string) {
		if revision != c.revision || strings.TrimSpace(browserstore.GetString(c.storeKey)) != raw {
			finish(errAICredentialChangedDuringMigration)
			return
		}
		c.saveForPasscode(key, record.Remember, newPasscode, done)
	}
	if record.Envelope == "" {
		persist(record.Key)
		return
	}
	env, ok := cryptobox.Parse([]byte(record.Envelope))
	if !ok {
		finish(errSyncEncryptEmpty)
		return
	}
	if oldPasscode == "" {
		finish(errVaultLocked)
		return
	}
	decryptDataset(env, oldPasscode, func(plain []byte, err error) {
		if err != nil {
			finish(err)
			return
		}
		persist(string(plain))
	})
}

// hydrateDeviceAIKey loads every provider's device credential after dataset
// hydration, and migrates OpenAI credentials written by older releases. A locked
// encrypted credential waits for onAppUnlocked, which calls this again after
// setting the passcode.
func hydrateDeviceAIKey() {
	app := appstate.Default
	if app == nil {
		return
	}
	for _, slot := range aiCredentialSlots {
		if slot.hydrate(app) {
			continue
		}
		if slot == openAICredential {
			migrateLegacyOpenAIKey(app)
		}
	}
}

// hydrate loads this slot's stored record into memory. It reports whether a
// record existed (even one still waiting for the passcode).
func (c *aiCredentialSlot) hydrate(app *appstate.App) bool {
	data := strings.TrimSpace(browserstore.GetString(c.storeKey))
	if data == "" {
		return false
	}
	record, err := aicred.Parse([]byte(data))
	if err != nil {
		app.Log().Error("stored AI credential is unreadable", "provider", c.provider, "err", err)
		return true
	}
	setRememberAIKey(record.Remember)
	if record.Envelope == "" {
		c.apply(record.Key)
		return true
	}
	if activePasscode == "" {
		return true
	}
	parsed, ok := cryptobox.Parse([]byte(record.Envelope))
	if !ok {
		app.Log().Error("stored AI credential envelope is unreadable", "provider", c.provider)
		return true
	}
	decryptDataset(parsed, activePasscode, func(plain []byte, err error) {
		if err != nil {
			app.Log().Error("stored AI credential could not be decrypted", "provider", c.provider, "err", err)
			return
		}
		c.apply(string(plain))
	})
	return true
}

// migrateLegacyOpenAIKey moves an OpenAI key from the dataset or the legacy
// standalone entry (both predate device credentials) into the device record
// before the next dataset write; the durable credential remains the recovery
// copy. There is no legacy Claude key to migrate: it was always device-scoped.
func migrateLegacyOpenAIKey(app *appstate.App) {
	settings := app.Settings()
	legacy := uistate.LoadAIKey()
	key := aicred.MigrationKey(settings.OpenAIKey, legacy, false)
	if key == "" {
		return
	}
	remember := strings.TrimSpace(settings.OpenAIKey) != "" || strings.TrimSpace(legacy) != ""
	openAICredential.save(key, remember, func(err error) {
		if err != nil {
			app.Log().Error("migrate OpenAI credential failed", "err", err)
			return
		}
		openAICredential.apply(key)
		uistate.ClearAIKey()
	})
}

// apply puts the key into the in-memory settings, where the AI calls read it.
func (c *aiCredentialSlot) apply(key string) {
	app := appstate.Default
	if app == nil {
		return
	}
	settings := app.Settings()
	c.set(&settings, strings.TrimSpace(key))
	if err := app.PutSettings(settings); err != nil {
		app.Log().Error("load AI credential into memory failed", "provider", c.provider, "err", err)
	}
}

func setRememberAIKey(remember bool) {
	pr := uistate.LoadPrefs().Normalize()
	if pr.RememberAIKey == remember {
		return
	}
	pr.RememberAIKey = remember
	uistate.PersistPrefs(pr)
	// Ensure the next prefs atom created by Settings reads the device-global value.
	uistate.SetPrefs(pr)
}

// persistRememberPreference keeps the UI's legacy preference field aligned with
// the device-global credential record while preserving every other preference.
func persistRememberPreference(remember bool) {
	pr := uistate.LoadPrefs().Normalize()
	pr.RememberAIKey = remember
	uistate.PersistPrefs(pr)
	uistate.SetPrefs(pr)
}
