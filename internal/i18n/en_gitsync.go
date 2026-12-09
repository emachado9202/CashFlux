// SPDX-License-Identifier: MIT

package i18n

// gitSyncKeys holds the English strings the git-like sync engine shows
// outside the conflicts screen. Merged via init so this file does not touch
// en.go.
var gitSyncKeys = Catalog{
	"sync.historyLost.question":    "The server lost its history. Upload everything from this device?",
	"sync.historyLost.freshDevice": "The server lost this household's sync history, so nothing was loaded or uploaded here. Open CashFlux on a device that already has the household and choose to upload everything from it, or ask the household's owner to.",
	"sync.keptLocalCopy.one":       "This device had no record of syncing this household, so it loaded the household from the server instead of sending its own data. Its earlier data, including %d record the server does not have or holds differently, was saved as a copy: download it in Settings, Data, to check or add anything back. Nothing was uploaded or deleted.",
	"sync.keptLocalCopy.other":     "This device had no record of syncing this household, so it loaded the household from the server instead of sending its own data. Its earlier data, including %d records the server does not have or holds differently, was saved as a copy: download it in Settings, Data, to check or add anything back. Nothing was uploaded or deleted.",
}

func init() {
	for k, v := range gitSyncKeys {
		english[k] = v
	}
}
