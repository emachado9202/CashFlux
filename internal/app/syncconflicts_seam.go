// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"log/slog"
	"reflect"
	"time"

	"github.com/monstercameron/CashFlux/internal/appstate"
	"github.com/monstercameron/CashFlux/internal/domain"
	"github.com/monstercameron/CashFlux/internal/syncconflict"
	"github.com/monstercameron/CashFlux/internal/syncconflictview"
	"github.com/monstercameron/CashFlux/internal/uistate"
	"github.com/monstercameron/GoWebComponents/v8/state"
)

// currentConflictResolver is the seam between the git-like sync engine and the
// conflicts screen (docs/GIT_LIKE_SYNC.md §UI). The engine wiring replaces it
// once, at boot, with a func returning its syncconflict.Resolver:
//
//	currentConflictResolver = func() syncconflict.Resolver { return engine.ConflictResolver() }
//
// It must return an untyped nil (not a typed nil pointer) while sync is not
// running; a typed nil is tolerated but treated the same way. Whenever the
// engine's conflict set changes (a pull adds conflicts, a resolution clears
// them) it calls notifySyncConflictsChanged so the badge and screen refresh.
var currentConflictResolver = func() syncconflict.Resolver { return nil }

// syncConflictsRevAtomID is the revision counter the badge and screen read
// through state.UseAtom, so a bump from any goroutine re-renders them.
const syncConflictsRevAtomID = "sync:conflictRev"

// syncConflictsRev is the non-hook handle to the revision counter.
var syncConflictsRev = state.NewGlobalAtom(syncConflictsRevAtomID, 0)

// syncConflictsUIAtomID holds the screen's save status, written from the
// goroutine that calls Resolve.
const syncConflictsUIAtomID = "sync:conflictUI"

// syncConflictsUIState is the conflicts screen's save status.
type syncConflictsUIState struct {
	// Busy is true while a Resolve call is running.
	Busy bool
	// Err is a plain-English error to show; empty when none.
	Err string
	// Saved counts the decisions saved by the last successful Resolve.
	Saved int
}

var syncConflictsUI = state.NewGlobalAtom(syncConflictsUIAtomID, syncConflictsUIState{})

// syncConflictsResolveTimeout bounds one Resolve call so a stalled engine never
// leaves the screen stuck in "saving".
const syncConflictsResolveTimeout = 30 * time.Second

// notifySyncConflictsChanged tells the badge and the conflicts screen that the
// engine's conflict set changed. Safe from any goroutine.
func notifySyncConflictsChanged() {
	syncConflictsRev.Update(func(n int) int { return n + 1 })
}

// activeConflictResolver returns the engine's resolver, or nil when sync is not
// running (no accessor, a nil interface, or a typed nil pointer).
func activeConflictResolver() syncconflict.Resolver {
	if currentConflictResolver == nil {
		return nil
	}
	r := currentConflictResolver()
	if r == nil {
		return nil
	}
	if v := reflect.ValueOf(r); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return r
}

// loadSyncConflicts returns the active resolver and its current conflicts.
func loadSyncConflicts() (syncconflict.Resolver, []syncconflict.Item) {
	r := activeConflictResolver()
	if r == nil {
		return nil, nil
	}
	return r, r.Conflicts()
}

// syncConflictsOptions supplies the view-model with the app's translator, the
// household's record names and the viewer's clock.
func syncConflictsOptions() syncconflictview.Options {
	return syncconflictview.Options{
		T:        uistate.T,
		Lookup:   syncConflictNameLookup,
		Location: time.Local,
		Now:      time.Now(),
	}
}

// syncConflictNameLookup resolves a record ID to its name from the loaded
// household, so references read as "Groceries" rather than an ID.
func syncConflictNameLookup(table, id string) (string, bool) {
	a := appstate.Default
	if a == nil {
		return "", false
	}
	switch table {
	case "accounts":
		for _, x := range a.Accounts() {
			if x.ID == id {
				return x.Name, true
			}
		}
	case "categories":
		for _, x := range a.Categories() {
			if x.ID == id {
				return x.Name, true
			}
		}
	case "members":
		if id == domain.GroupOwnerID {
			return uistate.T("syncConflicts.valueHousehold"), true
		}
		for _, x := range a.Members() {
			if x.ID == id {
				return x.Name, true
			}
		}
	case "budgets":
		for _, x := range a.Budgets() {
			if x.ID == id {
				return x.Name, true
			}
		}
	case "goals":
		for _, x := range a.Goals() {
			if x.ID == id {
				return x.Name, true
			}
		}
	case "institutions":
		for _, x := range a.Institutions() {
			if x.ID == id {
				return x.Name, true
			}
		}
	}
	return "", false
}

// submitSyncConflictResolutions validates the decisions against the current
// conflicts and hands them to the engine off the event loop: Resolve may wait
// on storage or the network, which must never block a click handler.
func submitSyncConflictResolutions(rs []syncconflict.Resolution) {
	resolver, items := loadSyncConflicts()
	if resolver == nil {
		syncConflictsUI.Set(syncConflictsUIState{Err: uistate.T("syncConflicts.errUnavailable")})
		return
	}
	if syncConflictsUI.Get().Busy {
		return
	}
	if err := syncconflictview.ValidateAll(items, rs); err != nil {
		slog.Warn("sync conflict decision rejected before saving", "error", err)
		syncConflictsUI.Set(syncConflictsUIState{Err: syncconflictview.ErrorMessage(err, uistate.T)})
		notifySyncConflictsChanged()
		return
	}
	syncConflictsUI.Set(syncConflictsUIState{Busy: true})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), syncConflictsResolveTimeout)
		defer cancel()
		if err := resolver.Resolve(ctx, rs); err != nil {
			slog.Warn("sync conflict resolution failed", "count", len(rs), "error", err)
			syncConflictsUI.Set(syncConflictsUIState{Err: syncconflictview.ErrorMessage(err, uistate.T)})
			notifySyncConflictsChanged()
			return
		}
		slog.Info("sync conflicts resolved", "count", len(rs))
		syncConflictsUI.Set(syncConflictsUIState{Saved: len(rs)})
		notifySyncConflictsChanged()
	}()
}
