// SPDX-License-Identifier: MIT

package i18n

func init() {
	for key, text := range (Catalog{
		"enc39.revokeFailed":         "Signed out on this device, but the server could not be reached. The session there can stay valid for up to 30 days. To end it sooner, sign in on another device and remove this one in Settings, Cloud, Devices.",
		"authCards.signOutOffline":   "You are signed out on this device only. The server %s could not be reached to end the session there, so it can stay valid for up to 30 days. To end it sooner, sign in on another device and remove this one in Settings, Cloud, Devices.",
		"authCards.signOutOfflineOK": "OK",
	}) {
		english[key] = text
	}
}
