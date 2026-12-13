// SPDX-License-Identifier: MIT

//go:build js && wasm

package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"sync"
	"syscall/js"
	"time"

	"github.com/monstercameron/CashFlux/internal/backendrpc"
)

// The bank connection page that hosts Plaid Link (web/bank-connect.js) and
// the channel each attempt talks on.
const (
	bankConnectPage          = "./bank-connect.html"
	bankConnectChannelPrefix = "cashflux-bank-connect-"
	// bankConnectWait is how long the app waits for the person to finish at
	// their bank before it gives up and closes the window.
	bankConnectWait = 15 * time.Minute
)

var (
	// errBankConnectBlocked means the browser blocked the sign-in window.
	errBankConnectBlocked = errors.New("the browser blocked the bank sign-in window")
	// errBankConnectUnavailable means this browser cannot run the bank
	// sign-in page (no BroadcastChannel).
	errBankConnectUnavailable = errors.New("this browser cannot open the bank sign-in")
)

// bankConnectWindow is one attempt's sign-in window and the channel to it.
//
// The window is opened straight from the click, before any server call, so
// the browser allows it. The app's Cross-Origin-Opener-Policy puts the page in
// another browsing context group: the app's handle to the window reads as
// closed at once, so it is never polled. The page reports a window closed by
// hand as a cancel (pagehide), and the attempt gives up after bankConnectWait.
//
// Browser callbacks never block: they only close ready or offer a reply to a
// buffered channel; goroutines wait on those.
type bankConnectWindow struct {
	id       string
	channel  js.Value
	listener js.Func

	ready     chan struct{}
	readyOnce sync.Once
	replies   chan bankConnectReply
	closeOnce sync.Once
}

// openBankConnectWindow opens the sign-in window and starts listening to it.
// It must run inside the click handler.
func openBankConnectWindow() (*bankConnectWindow, error) {
	window := js.Global().Get("window")
	channelCtor := js.Global().Get("BroadcastChannel")
	if !window.Truthy() || channelCtor.Type() != js.TypeFunction {
		return nil, errBankConnectUnavailable
	}
	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	w := &bankConnectWindow{id: base64.RawURLEncoding.EncodeToString(raw),
		ready: make(chan struct{}), replies: make(chan bankConnectReply, 1)}
	// Listen before the page can load, so its first message is not missed.
	w.channel = channelCtor.New(bankConnectChannelPrefix + w.id)
	w.listener = js.FuncOf(func(_ js.Value, args []js.Value) any {
		if len(args) > 0 {
			w.onMessage(args[0].Get("data"))
		}
		return nil
	})
	w.channel.Set("onmessage", w.listener)
	pageURL := js.Global().Get("URL").New(bankConnectPage, js.Global().Get("document").Get("baseURI"))
	pageURL.Set("hash", "s="+w.id)
	popup := window.Call("open", pageURL.Call("toString"), "cashflux-bank-connect", "popup,width=480,height=760")
	if !popup.Truthy() {
		w.close()
		return nil, errBankConnectBlocked
	}
	return w, nil
}

// onMessage takes the page's messages for this attempt.
func (w *bankConnectWindow) onMessage(data js.Value) {
	if data.Type() != js.TypeObject || jsString(data.Get("session")) != w.id {
		return
	}
	var reply bankConnectReply
	switch kind := jsString(data.Get("type")); kind {
	case "ready":
		w.readyOnce.Do(func() { close(w.ready) })
		return
	case "success":
		reply = bankConnectReply{Kind: kind, PublicToken: jsString(data.Get("publicToken")),
			Institution: jsString(data.Get("institution")), InstitutionID: jsString(data.Get("institutionId"))}
	case "cancel":
		reply = bankConnectReply{Kind: kind}
	case "failure":
		reply = bankConnectReply{Kind: kind, ErrorCode: jsString(data.Get("errorCode"))}
	default:
		return
	}
	select {
	case w.replies <- reply:
	default:
		// The first reply decides the attempt.
	}
}

// post sends a message for this attempt to the page.
func (w *bankConnectWindow) post(fields map[string]any) {
	msg := js.Global().Get("Object").New()
	msg.Set("session", w.id)
	for k, v := range fields {
		msg.Set(k, v)
	}
	w.channel.Call("postMessage", msg)
}

// run hands Plaid Link's token to the page once it is listening and waits for
// its reply. A reply that comes first (the window closed early) ends the wait.
func (w *bankConnectWindow) run(ctx context.Context, linkToken string) (bankConnectReply, error) {
	select {
	case <-w.ready:
	case reply := <-w.replies:
		return reply, nil
	case <-ctx.Done():
		return bankConnectReply{}, ctx.Err()
	}
	w.post(map[string]any{"type": "config", "linkToken": linkToken})
	select {
	case reply := <-w.replies:
		return reply, nil
	case <-ctx.Done():
		return bankConnectReply{}, ctx.Err()
	}
}

// bankConnectCloseWait is how long close waits for a page that has not loaded
// yet (Plaid's script loads first), so it still hears that it should close.
const bankConnectCloseWait = 30 * time.Second

// close tells the page to close and stops listening, once. A page that has not
// said it is ready would miss the message, so close waits for it, up to
// bankConnectCloseWait, without blocking the caller.
func (w *bankConnectWindow) close() {
	w.closeOnce.Do(func() {
		finish := func() {
			w.post(map[string]any{"type": "close"})
			w.channel.Set("onmessage", js.Null())
			w.channel.Call("close")
			w.listener.Release()
		}
		select {
		case <-w.ready:
			finish()
		default:
			go func() {
				timer := time.NewTimer(bankConnectCloseWait)
				defer timer.Stop()
				select {
				case <-w.ready:
				case <-timer.C:
				}
				finish()
			}()
		}
	})
}

// openBankConnect runs Plaid Link in the window for the session the server
// started and returns what it answered. A repair (update mode) completes with
// no public token.
func openBankConnect(ctx context.Context, w *bankConnectWindow, start backendrpc.StartBankLinkResponse, repair bool) (bankConnectAnswer, error) {
	reply, err := w.run(ctx, start.LinkToken)
	if err != nil {
		return bankConnectAnswer{}, err
	}
	if reply.Kind == "failure" && reply.ErrorCode != "" {
		logBankConnect("bank sign-in reported an error", errors.New(reply.ErrorCode))
	}
	return bankConnectAnswerFor(start, reply, repair)
}
