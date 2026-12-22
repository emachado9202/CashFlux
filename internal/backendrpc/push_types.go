// SPDX-License-Identifier: MIT

package backendrpc

// Push method names. Every method requires an authenticated caller with
// access to the addressed workspace. A device subscribes itself: the server
// then sends it the workspace's bank notifications (new transactions, a bank
// that needs signing in again) through the browser's push service.
const (
	MethodPushConfig      = "/cashflux.v2.Push/Config"
	MethodPushSubscribe   = "/cashflux.v2.Push/Subscribe"
	MethodPushUnsubscribe = "/cashflux.v2.Push/Unsubscribe"
	MethodPushTest        = "/cashflux.v2.Push/Test"
)

// PushConfigRequest asks whether this server sends push notifications.
type PushConfigRequest struct {
	BankWorkspace
	// Endpoint, when set, is this device's current push endpoint, so the
	// response can say whether the server still has it.
	Endpoint string `json:"endpoint,omitempty"`
}

// PushConfigResponse is the server's push setup.
type PushConfigResponse struct {
	// Enabled is false when the operator has not set push up.
	Enabled bool `json:"enabled"`
	// PublicKey is the key a browser subscribes with (base64url). A device
	// subscribed with another key must subscribe again.
	PublicKey string `json:"publicKey,omitempty"`
	// Subscribed reports whether the request's Endpoint is registered for
	// this workspace and caller.
	Subscribed bool `json:"subscribed,omitempty"`
}

// PushSubscribeRequest registers a browser's push subscription for a
// workspace's notifications. Registering an endpoint again replaces it.
type PushSubscribeRequest struct {
	BankWorkspace
	// Endpoint, P256DH and Auth are the browser's PushSubscription.
	Endpoint string `json:"endpoint"`
	P256DH   string `json:"p256dh"`
	Auth     string `json:"auth"`
	// Label names the device for the person ("iPhone"); optional.
	Label string `json:"label,omitempty"`
}

// PushSubscribeResponse is empty.
type PushSubscribeResponse struct{}

// PushUnsubscribeRequest removes the caller's subscription for an endpoint.
// It needs no workspace: a device signing out removes itself everywhere.
type PushUnsubscribeRequest struct {
	Endpoint string `json:"endpoint"`
}

// PushUnsubscribeResponse is empty.
type PushUnsubscribeResponse struct{}

// PushTestRequest asks for a test notification on the caller's own endpoint.
type PushTestRequest struct {
	BankWorkspace
	Endpoint string `json:"endpoint"`
}

// PushTestResponse reports whether the push service accepted the message.
type PushTestResponse struct {
	Sent bool `json:"sent"`
}
