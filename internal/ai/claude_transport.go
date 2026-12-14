// SPDX-License-Identifier: MIT

//go:build js && wasm

package ai

// The Claude side of the browser transport. Every public Send*/FetchModels
// function in transport.go hands its call here when its base URL is Anthropic's
// (see IsClaudeBaseURL), so screens choose a provider simply by passing the
// resolved key, base URL and model — no screen branches on the provider.
//
// The SDK uses Go's net/http, which in js/wasm is carried by the browser's
// fetch. A request blocks the goroutine that makes it, so each call runs on its
// own goroutine (never inside a JS callback) and delivers its outcome to the
// callbacks from there, exactly as the server-proxy transport does.

import (
	"context"
	"errors"
	"strings"
	"time"
)

// claudeCallTimeout bounds one Claude call. Claude streams, so a long answer is
// not a stalled one; the bound only catches a connection that has gone silent.
const claudeCallTimeout = 5 * time.Minute

// runClaude runs call on a goroutine. onDelta (optional) receives each fragment
// of visible text; exactly one of onResult / onError fires unless the returned
// cancel function is called first, after which neither does.
func runClaude(apiKey string, call claudeCall, onDelta func(string), onResult func(Message, Usage), onError func(string)) func() {
	if strings.TrimSpace(apiKey) == "" {
		onError("Add your Claude API key in Settings → AI first.")
		return noopCancel
	}
	ctx, cancelContext := context.WithTimeout(context.Background(), claudeCallTimeout)
	cancelled := false
	cancel := func() {
		if cancelled {
			return
		}
		cancelled = true
		cancelContext()
	}
	go func() {
		defer cancelContext()
		delta := func(text string) {
			if !cancelled && onDelta != nil {
				onDelta(text)
			}
		}
		msg, usage, err := newClaudeClient(apiKey, "").send(ctx, call, delta)
		if cancelled {
			return
		}
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			onError(err.Error())
			return
		}
		onResult(msg, usage)
	}()
	return cancel
}

// runClaudeText is runClaude for callers that want only the reply's text.
func runClaudeText(apiKey string, call claudeCall, onResult func(string, Usage), onError func(string)) func() {
	return runClaude(apiKey, call, nil, func(m Message, u Usage) { onResult(m.Content, u) }, onError)
}

// claudeVisionMessages builds the system + user pair a vision or file call sends;
// the image or PDF itself rides along as the call's attachment.
func claudeVisionMessages(systemPrompt, userText string) []Message {
	return []Message{{Role: RoleSystem, Content: systemPrompt}, {Role: RoleUser, Content: userText}}
}

// fetchClaudeModels lists the models the key can use through Anthropic's Models
// API, on a goroutine, with the same contract as FetchModels.
func fetchClaudeModels(apiKey string, onResult func([]string), onError func(string)) func() {
	if strings.TrimSpace(apiKey) == "" {
		onError("Add your Claude API key in Settings → AI to see its models.")
		return noopCancel
	}
	ctx, cancelContext := context.WithTimeout(context.Background(), 30*time.Second)
	cancelled := false
	go func() {
		defer cancelContext()
		ids, err := newClaudeClient(apiKey, "").listModels(ctx)
		if cancelled {
			return
		}
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				onError(err.Error())
			}
			return
		}
		onResult(SortModelIDs(ids, ""))
	}()
	return func() {
		cancelled = true
		cancelContext()
	}
}
