// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"syscall/js"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
	"github.com/monstercameron/CashFlux/internal/pushview"
	"github.com/monstercameron/CashFlux/internal/uistate"
)

const (
	// pushCallLimit bounds one round of talking to the browser and the server
	// about this device's notifications.
	pushCallLimit = 20 * time.Second
	// pushLeaveLimit bounds removing this device at sign-out, which must not
	// hold the sign-out up.
	pushLeaveLimit = 5 * time.Second
	// pushReconcileDelay lets sign-in and sync settle before the first check.
	pushReconcileDelay = 12 * time.Second
)

var errPushHelperMissing = errors.New("this page has no push helper")

// pushDevice is what web/push.js reports about this device.
type pushDevice struct {
	pushview.Browser
	// P256DH and Auth are the subscription's keys, which the server encrypts
	// to.
	P256DH string
	Auth   string
	// Err is why the last browser call failed; empty when it did not.
	Err string
}

func readPushDevice(v js.Value) pushDevice {
	if v.Type() != js.TypeObject {
		return pushDevice{Err: "no answer"}
	}
	return pushDevice{
		Browser: pushview.Browser{Supported: v.Get("supported").Truthy(), NeedsInstall: v.Get("needsInstall").Truthy(),
			Permission: jsString(v.Get("permission")), Endpoint: jsString(v.Get("endpoint")), Key: jsString(v.Get("key"))},
		P256DH: jsString(v.Get("p256dh")), Auth: jsString(v.Get("auth")), Err: jsString(v.Get("error")),
	}
}

// pushHelperCall starts one web/push.js call and returns its promise. It runs
// in the caller's own turn, which matters for enable: the browser accepts a
// permission request only straight from a tap.
func pushHelperCall(method string, args ...any) (js.Value, error) {
	helper := js.Global().Get("cashfluxPush")
	if helper.Type() != js.TypeObject {
		return js.Undefined(), errPushHelperMissing
	}
	return helper.Call(method, args...), nil
}

// awaitPushDevice waits for a web/push.js promise, which always resolves.
func awaitPushDevice(ctx context.Context, promise js.Value) pushDevice {
	done := make(chan pushDevice, 1)
	var once sync.Once
	var ok, bad js.Func
	finish := func(d pushDevice) {
		once.Do(func() {
			done <- d
			ok.Release()
			bad.Release()
		})
	}
	ok = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) == 0 {
			finish(pushDevice{Err: "no answer"})
		} else {
			finish(readPushDevice(args[0]))
		}
		return nil
	})
	bad = js.FuncOf(func(js.Value, []js.Value) any {
		finish(pushDevice{Err: "failed"})
		return nil
	})
	promise.Call("then", ok, bad)
	select {
	case d := <-done:
		return d
	case <-ctx.Done():
		return pushDevice{Err: "timed out"}
	}
}

// pushDeviceState asks the browser what this device can do.
func pushDeviceState(ctx context.Context) pushDevice {
	promise, err := pushHelperCall("state")
	if err != nil {
		return pushDevice{}
	}
	return awaitPushDevice(ctx, promise)
}

// pushServerState asks the server about this device for the active
// workspace. Signed out or with sync turned off, it answers without calling.
func pushServerState(ctx context.Context, endpoint string) (pushview.Server, error) {
	ws, ok := bankWorkspace()
	if !ok || !backendSessionReady() {
		return pushview.Server{SyncOff: pushSyncTurnedOff()}, nil
	}
	resp, err := sharingCall[backendrpc.PushConfigRequest, backendrpc.PushConfigResponse](ctx, backendrpc.MethodPushConfig,
		backendrpc.PushConfigRequest{BankWorkspace: ws, Endpoint: endpoint})
	if err != nil {
		return pushview.Server{SignedIn: true}, err
	}
	return pushview.Server{SignedIn: true, Enabled: resp.Enabled, PublicKey: resp.PublicKey, Subscribed: resp.Subscribed}, nil
}

// pushSyncTurnedOff reports whether this device holds a sign-in but has sync
// turned off, which reads as signed out to everything that needs the server.
func pushSyncTurnedOff() bool {
	pr := uistate.LoadPrefs().Normalize()
	return pr.BackendDisabled && (signedInUserID() != "" || effectiveServerToken(pr) != "")
}

// pushRegister gives the server this device's subscription for the active
// workspace.
func pushRegister(ctx context.Context, d pushDevice) error {
	ws, ok := bankWorkspace()
	if !ok {
		return errors.New("no workspace is syncing to a server")
	}
	_, err := sharingCall[backendrpc.PushSubscribeRequest, backendrpc.PushSubscribeResponse](ctx, backendrpc.MethodPushSubscribe,
		backendrpc.PushSubscribeRequest{BankWorkspace: ws, Endpoint: d.Endpoint, P256DH: d.P256DH, Auth: d.Auth, Label: pushDeviceLabel()})
	return err
}

// pushDeviceLabel names this device for the server's records.
func pushDeviceLabel() string {
	label := jsString(js.Global().Get("navigator").Get("platform"))
	if len(label) > 40 {
		label = label[:40]
	}
	return label
}

// pushSnapshot is this device's notification state, from the browser and the
// server together.
type pushSnapshot struct {
	Device pushDevice
	Server pushview.Server
	// Failed is whether the server could not be asked.
	Failed bool
}

// State is what the setting shows.
func (s pushSnapshot) State() pushview.State { return pushview.StateOf(s.Device.Browser, s.Server) }

func loadPushSnapshot(ctx context.Context) pushSnapshot {
	device := pushDeviceState(ctx)
	server, err := pushServerState(ctx, device.Endpoint)
	if err != nil {
		logSyncError("read notification settings failed", err)
	}
	return pushSnapshot{Device: device, Server: server, Failed: err != nil}
}

// turnPushOn subscribes this device and registers it. It must be called
// straight from the tap, with the server's key already in hand; done runs
// later with the new state and whether it worked.
func turnPushOn(publicKey string, done func(pushSnapshot, bool)) {
	promise, err := pushHelperCall("enable", publicKey)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pushCallLimit)
		defer cancel()
		if err != nil {
			done(loadPushSnapshot(ctx), false)
			return
		}
		device := awaitPushDevice(ctx, promise)
		if device.Endpoint == "" {
			// Refused, dismissed or failed: the snapshot says which.
			done(loadPushSnapshot(ctx), device.Permission == "denied")
			return
		}
		if err := pushRegister(ctx, device); err != nil {
			logSyncError("register this device for notifications failed", err)
			// Leave no subscription the server does not know about.
			if p, err := pushHelperCall("disable"); err == nil {
				awaitPushDevice(ctx, p)
			}
			done(loadPushSnapshot(ctx), false)
			return
		}
		done(loadPushSnapshot(ctx), true)
	}()
}

// turnPushOff ends this device's subscription and tells the server.
func turnPushOff(done func(pushSnapshot, bool)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pushCallLimit)
		defer cancel()
		ok := leavePush(ctx)
		done(loadPushSnapshot(ctx), ok)
	}()
}

// leavePush removes this device's subscription from the browser and the
// server, and reports whether both went through. The browser side is what
// stops notifications; a server row left behind is removed the first time
// its push service reports the subscription gone.
func leavePush(ctx context.Context) bool {
	promise, err := pushHelperCall("disable")
	if err != nil {
		return false
	}
	device := awaitPushDevice(ctx, promise)
	if device.Err != "" {
		return false
	}
	if device.Endpoint == "" || !backendSessionReady() {
		return true
	}
	if _, err := sharingCall[backendrpc.PushUnsubscribeRequest, backendrpc.PushUnsubscribeResponse](ctx, backendrpc.MethodPushUnsubscribe,
		backendrpc.PushUnsubscribeRequest{Endpoint: device.Endpoint}); err != nil {
		logSyncError("remove this device's notifications failed", err)
		return false
	}
	return true
}

// leavePushThen removes this device's notifications before a sign-out, while
// the session can still say so to the server, then runs next. It never holds
// the sign-out longer than pushLeaveLimit.
func leavePushThen(next func()) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pushLeaveLimit)
		defer cancel()
		leavePush(ctx)
		next()
	}()
}

// sendPushTest asks the server for a test notification on this device.
func sendPushTest(endpoint string, done func(bool)) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), pushCallLimit)
		defer cancel()
		ws, ok := bankWorkspace()
		if !ok {
			done(false)
			return
		}
		resp, err := sharingCall[backendrpc.PushTestRequest, backendrpc.PushTestResponse](ctx, backendrpc.MethodPushTest,
			backendrpc.PushTestRequest{BankWorkspace: ws, Endpoint: endpoint})
		if err != nil {
			logSyncError("send test notification failed", err)
		}
		done(err == nil && resp.Sent)
	}()
}

var (
	pushReconcileStarted atomic.Bool
	pushReconciling      atomic.Bool
)

// startPushReconcile checks this device's registration once the app has
// settled after opening. It is safe to call more than once.
func startPushReconcile() {
	if !pushReconcileStarted.CompareAndSwap(false, true) {
		return
	}
	go func() {
		time.Sleep(pushReconcileDelay)
		requestPushReconcile()
	}()
}

// requestPushReconcile repairs the registration of a device that has
// notifications on: the server lost it, the person opened another workspace
// or signed in as someone else, or the server's key changed. A device that
// never turned them on, or turned them off, has no subscription and is left
// alone, so this never asks for permission.
func requestPushReconcile() {
	if !pushReconciling.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer pushReconciling.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), pushCallLimit)
		defer cancel()
		snap := loadPushSnapshot(ctx)
		if snap.Failed {
			return
		}
		device := snap.Device
		switch pushview.Reconcile(device.Browser, snap.Server) {
		case pushview.ActionNone:
			return
		case pushview.ActionResubscribe:
			promise, err := pushHelperCall("enable", snap.Server.PublicKey)
			if err != nil {
				return
			}
			if device = awaitPushDevice(ctx, promise); device.Endpoint == "" {
				return
			}
		}
		if err := pushRegister(ctx, device); err != nil {
			logSyncError("restore this device's notifications failed", err)
		}
	}()
}
