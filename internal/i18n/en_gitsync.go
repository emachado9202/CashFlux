// SPDX-License-Identifier: MIT

package i18n

// gitSyncKeys holds the English strings the git-like sync engine shows
// outside the conflicts screen. Merged via init so this file does not touch
// en.go.
var gitSyncKeys = Catalog{
	"sync.keptLocalCopy": "This device now shows your household from the server. What it held before was saved as a copy you can download in Settings, Data.",
}

func init() {
	for k, v := range gitSyncKeys {
		english[k] = v
	}
}
