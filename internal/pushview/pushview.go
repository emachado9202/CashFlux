// SPDX-License-Identifier: MIT

// Package pushview decides what the bank-notifications setting shows on a
// device and what the app must do to keep the device registered, from what
// the browser and the server each report.
//
// Whether notifications are on is a fact about one device: the browser holds
// a push subscription and the server holds its row. It is never a synced
// setting, which would turn it on for a phone because a laptop turned it on.
package pushview

// Browser is what this device's browser reports.
type Browser struct {
	// Supported is whether the browser can receive push notifications here.
	Supported bool
	// NeedsInstall is whether this is an iPhone or iPad showing the app in
	// Safari, where push works only once the app is on the Home Screen.
	NeedsInstall bool
	// Permission is the notification permission: "granted", "denied" or
	// "default" (not asked yet).
	Permission string
	// Endpoint is the address of the browser's push subscription; empty when
	// it has none.
	Endpoint string
	// Key is the server key the subscription was made with (base64url);
	// empty when the browser does not report it.
	Key string
}

// Server is what the server reports for this device and workspace.
type Server struct {
	// SignedIn is whether the app syncs this workspace to a server the person
	// is signed in to.
	SignedIn bool
	// SyncOff is whether the person is signed in to a server but sync is
	// turned off on this device. It only matters when SignedIn is false.
	SyncOff bool
	// Enabled is whether the server sends push notifications at all.
	Enabled bool
	// PublicKey is the key a browser must subscribe with (base64url).
	PublicKey string
	// Subscribed is whether the server holds Browser.Endpoint for this
	// workspace and person.
	Subscribed bool
}

// State is what the setting shows.
type State int

const (
	// StateOff means notifications can be turned on here and are not.
	StateOff State = iota
	// StateOn means this device receives notifications.
	StateOn
	// StateSignedOut means there is no server to send them.
	StateSignedOut
	// StateServerOff means the server is not set up to send them.
	StateServerOff
	// StateNeedsInstall means the app must be on the Home Screen first.
	StateNeedsInstall
	// StateUnsupported means this browser cannot receive them.
	StateUnsupported
	// StateBlocked means the person refused notifications for this app in
	// the browser, and only they can allow them again there.
	StateBlocked
	// StateSyncOff means the person is signed in but sync is turned off on
	// this device, so the server cannot be asked.
	StateSyncOff
)

// StateOf is what the setting shows for b and s. The reasons a device cannot
// be turned on are ordered by what the person can do about them first.
func StateOf(b Browser, s Server) State {
	switch {
	case !s.SignedIn && s.SyncOff:
		return StateSyncOff
	case !s.SignedIn:
		return StateSignedOut
	case !s.Enabled:
		return StateServerOff
	case b.NeedsInstall:
		return StateNeedsInstall
	case !b.Supported:
		return StateUnsupported
	case b.Permission == "denied":
		return StateBlocked
	case registered(b, s):
		return StateOn
	default:
		return StateOff
	}
}

// Waiting reports whether st can change without the person touching this
// setting: signing in or turning sync on happens elsewhere.
func (st State) Waiting() bool { return st == StateSignedOut || st == StateSyncOff }

// CanTurnOn reports whether the toggle does anything in st.
func (st State) CanTurnOn() bool { return st == StateOff || st == StateOn }

// MessageKey is the i18n key of the sentence under the setting for st.
func (st State) MessageKey() string {
	switch st {
	case StateOn:
		return "push.on"
	case StateSignedOut:
		return "push.signedOut"
	case StateSyncOff:
		return "push.syncOff"
	case StateServerOff:
		return "push.serverOff"
	case StateNeedsInstall:
		return "push.needsInstall"
	case StateUnsupported:
		return "push.unsupported"
	case StateBlocked:
		return "push.blocked"
	default:
		return "push.off"
	}
}

func registered(b Browser, s Server) bool {
	return b.Permission == "granted" && b.Endpoint != "" && !staleKey(b, s) && s.Subscribed
}

// staleKey reports whether the browser's subscription was made with a key
// the server no longer uses. A browser that does not say which key it used
// is taken at its word: the server holding its endpoint is the evidence.
func staleKey(b Browser, s Server) bool {
	return b.Key != "" && b.Key != s.PublicKey
}

// Action is what the app does, without asking, to keep a device that was
// turned on registered.
type Action int

const (
	// ActionNone leaves things as they are.
	ActionNone Action = iota
	// ActionRegister sends the browser's existing subscription to the server
	// again: the server lost it, or the person opened another workspace or
	// signed in as someone else on this browser.
	ActionRegister
	// ActionResubscribe replaces the browser's subscription, which was made
	// with a key the server no longer uses, and registers the new one.
	ActionResubscribe
)

// Reconcile is the repair a device needs when the app opens. A device with
// no subscription is one the person never turned on, or turned off, and is
// left alone; so is one that can no longer show notifications.
func Reconcile(b Browser, s Server) Action {
	if !s.SignedIn || !s.Enabled || s.PublicKey == "" || !b.Supported || b.Permission != "granted" || b.Endpoint == "" {
		return ActionNone
	}
	if staleKey(b, s) {
		return ActionResubscribe
	}
	if !s.Subscribed {
		return ActionRegister
	}
	return ActionNone
}
