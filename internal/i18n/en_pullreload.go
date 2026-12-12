// SPDX-License-Identifier: MIT

package i18n

// pullReloadKeys are what the pull-to-reload indicator announces to screen
// readers as the pull progresses.
var pullReloadKeys = Catalog{
	"pullReload.pull":      "Pull down to reload",
	"pullReload.release":   "Release to reload",
	"pullReload.reloading": "Reloading…",
}

func init() {
	for key, value := range pullReloadKeys {
		english[key] = value
	}
}
