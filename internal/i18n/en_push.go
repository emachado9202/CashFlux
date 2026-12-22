// SPDX-License-Identifier: MIT

package i18n

func init() {
	for key, value := range map[string]string{
		"push.title":        "Bank notifications on this device",
		"push.desc":         "Hear about it when your bank sends new transactions or needs you to sign in again. The notification names the bank and how many transactions arrived, never amounts or where you spent.",
		"push.off":          "Off on this device.",
		"push.on":           "On for this device. Everyone in this household who turns this on gets the same notifications.",
		"push.signedOut":    "Sign in and sync this household with a server to get bank notifications.",
		"push.syncOff":      "Sync is turned off on this device. Turn it on in Settings, under Cloud, to get bank notifications.",
		"push.serverOff":    "This server is not set up to send notifications yet.",
		"push.needsInstall": "On iPhone and iPad, add CashFlux to your Home Screen first: tap Share, then Add to Home Screen, and open it from there.",
		"push.unsupported":  "Notifications are not available in this app or browser. Open CashFlux in Safari, Chrome, Firefox or Edge to turn them on.",
		"push.blocked":      "Notifications are blocked for CashFlux. Allow them in your browser or phone settings, then come back here.",
		"push.checking":     "Checking this device…",
		"push.working":      "One moment…",
		"push.failed":       "That did not work. Check your connection and try again.",
		"push.test":         "Send a test",
		"push.testSent":     "Sent. It should arrive in a moment.",
		"push.testFailed":   "The test could not be sent. Turn this off and on again, then try once more.",
	} {
		english[key] = value
	}
}
