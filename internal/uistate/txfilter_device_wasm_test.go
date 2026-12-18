// SPDX-License-Identifier: MIT

//go:build js && wasm

package uistate

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/txnfilter"
)

// The Transactions filter describes one screen, so it stays on the device
// that chose it. A computer showing every row on one page must not hand that
// page size to a phone through the synced dataset.
func TestTxFilterStaysOnThisDevice(t *testing.T) {
	app := txFilterInitialApp(t)

	// A copy that arrived through sync from another device.
	synced := `{"periodPreset":"all-dates","pageSize":-1,"text":"From the computer"}`
	if err := app.SetKV(txFilterStoreID, synced); err != nil {
		t.Fatal(err)
	}
	if got, want := loadTxFilter(), defaultTxFilterAt(time.Now()); got != want {
		t.Fatalf("filter read the synced copy: got %+v, want this device's default %+v", got, want)
	}

	chosen := TxFilter{Text: "Groceries", PeriodPreset: txnfilter.PeriodLastMonth, PageSize: 50}
	PersistTxFilter(chosen)
	if got := loadTxFilter(); got.Text != "Groceries" || got.PageSize != 50 || got.PeriodPreset != txnfilter.PeriodLastMonth {
		t.Fatalf("this device's filter was not kept: %+v", got)
	}
	if raw, ok := app.GetKV(txFilterStoreID); !ok || raw != synced {
		t.Fatalf("filter write reached the synced dataset: %q (present %v)", raw, ok)
	}
}
