// SPDX-License-Identifier: MIT

//go:build js && wasm

package screens

import (
	"testing"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/smart"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/testkit/render"
	"github.com/monstercameron/GoWebComponents/v8/ui"
)

// renderDigestDriver mounts the headless digest driver over a small household
// whose SMART settings use the given digest cadence.
func renderDigestDriver(t *testing.T, cad smart.Cadence) *render.Fixture {
	t.Helper()
	app := primarySmartApp(t, "Cafe")
	previous := appstate.Default
	appstate.Default = app
	t.Cleanup(func() { appstate.Default = previous })
	uistate.SaveSmartSettings(smart.Settings{}.SetCadence(digestCode, cad))
	f := render.New(t, render.WithQueuedScheduler())
	t.Cleanup(f.Cleanup)
	t.Cleanup(func() { f.Render(ui.Fragment()); f.Stabilize() })
	f.Render(ui.CreateElement(SmartDigestDriver, struct{}{}))
	f.Stabilize()
	return f
}

func smartSettingsRaw(t *testing.T) string {
	t.Helper()
	raw, _ := appstate.Default.GetSettingKV("cashflux:smart-settings")
	return raw
}

// Two open devices looped on cashflux:smart-settings: a live digest stamped
// its run, the stamp synced to the other device, changed that device's effect
// key, and the always-due digest ran and stamped again there.
func TestLiveDigestNeitherStampsNorAnswersAnotherDevicesStamp(t *testing.T) {
	f := renderDigestDriver(t, smart.CadenceLive)
	if last := uistate.LoadSmartSettings().LastRunAt(digestCode); !last.IsZero() {
		t.Fatalf("live digest stamped its run at %v", last)
	}

	// Another device's stamp arrives through sync.
	remote := uistate.LoadSmartSettings().MarkRun(digestCode, time.Now().Add(-time.Minute))
	uistate.SaveSmartSettings(remote)
	arrived := smartSettingsRaw(t)
	uistate.BumpDataRevision()
	f.Stabilize()
	if got := smartSettingsRaw(t); got != arrived {
		t.Fatalf("live digest rewrote the settings after another device's stamp:\nwas  %s\nnow  %s", arrived, got)
	}
}

func TestDailyDigestStampsItsRun(t *testing.T) {
	renderDigestDriver(t, smart.CadenceDaily)
	if last := uistate.LoadSmartSettings().LastRunAt(digestCode); last.IsZero() {
		t.Fatal("daily digest ran without stamping, so its window would never close")
	}
}
