// SPDX-License-Identifier: MIT

package ai

// The Claude client: the only code that talks to Anthropic. It uses the official
// Go SDK, which runs natively (so it is tested against an httptest server) and in
// the browser, where Go's net/http is carried by fetch. It is synchronous; the
// wasm transport runs it on a goroutine and hands the result to the callbacks.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// claudeClient wraps an SDK client configured with the person's own key.
type claudeClient struct {
	api anthropic.Client
}

// newClaudeClient builds a client for the key. baseURL overrides the API host
// (tests point it at an httptest server); blank means Anthropic's own. The
// browser-access header is what lets a page call the API directly with a key the
// person supplied — the same bring-your-own-key model the OpenAI path uses.
func newClaudeClient(apiKey, baseURL string, extra ...option.RequestOption) claudeClient {
	opts := []option.RequestOption{
		option.WithAPIKey(strings.TrimSpace(apiKey)),
		option.WithHeader("anthropic-dangerous-direct-browser-access", "true"),
	}
	if b := strings.TrimRight(strings.TrimSpace(baseURL), "/"); b != "" {
		opts = append(opts, option.WithBaseURL(b))
	}
	opts = append(opts, extra...)
	return claudeClient{api: anthropic.NewClient(opts...)}
}

// claudeError converts an SDK or network error into a plain-English error. A
// cancellation stays a context error so the caller can stay silent about it.
func claudeError(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	return errors.New(ClaudeErrorMessage(err))
}

// send runs one call to completion and returns the assistant's message and the
// total usage. Every error it returns is already a plain-English sentence for
// the person, except context.Canceled. Every call streams — Claude recommends it for long outputs and it
// is what makes live text possible — and onDelta, when non-nil, receives each
// fragment of visible text as it arrives. A turn Claude pauses (a long web
// search) is resumed by re-sending it unchanged, up to claudeMaxPauseResumes
// times; the usage of every round is summed. The stop reason is checked before
// any content is used, so a refusal that arrives after some text still ends in an
// error, never in a half answer.
func (c claudeClient) send(ctx context.Context, call claudeCall, onDelta func(string)) (Message, Usage, error) {
	params, err := buildClaudeParams(call)
	if err != nil {
		return Message{}, Usage{}, err
	}
	var usage Usage
	var raw []json.RawMessage
	for round := 0; ; round++ {
		reply, err := c.stream(ctx, params, onDelta)
		if err != nil {
			return Message{}, Usage{}, err
		}
		usage = addUsage(usage, claudeUsage(reply.Usage))
		for _, block := range reply.Content {
			raw = append(raw, json.RawMessage(block.RawJSON()))
		}
		stop := string(reply.StopReason)
		if stop == StopPauseTurn && round < claudeMaxPauseResumes {
			params.Messages = append(params.Messages, reply.ToParam())
			continue
		}
		msg, err := claudeReply(stop, raw, call.structured())
		if err != nil {
			return Message{}, usage, err
		}
		return msg, usage, nil
	}
}

// stream sends one request and accumulates the streamed events into the final
// message, forwarding visible text deltas.
func (c claudeClient) stream(ctx context.Context, params anthropic.BetaMessageNewParams, onDelta func(string)) (anthropic.BetaMessage, error) {
	s := c.api.Beta.Messages.NewStreaming(ctx, params)
	defer s.Close()
	var reply anthropic.BetaMessage
	for s.Next() {
		event := s.Current()
		if err := reply.Accumulate(event); err != nil {
			return anthropic.BetaMessage{}, errors.New("Couldn't read Claude's reply. Try asking again.")
		}
		if onDelta == nil || event.Type != "content_block_delta" {
			continue
		}
		if event.Delta.Type == "text_delta" && event.Delta.Text != "" {
			onDelta(event.Delta.Text)
		}
	}
	if err := s.Err(); err != nil {
		return anthropic.BetaMessage{}, claudeError(err)
	}
	if reply.StopReason == "" {
		return anthropic.BetaMessage{}, errors.New("The answer stopped part-way through. Try asking again.")
	}
	return reply, nil
}

// listModels returns every model id the key can use, newest first as Anthropic
// lists them.
func (c claudeClient) listModels(ctx context.Context) ([]string, error) {
	pager := c.api.Models.ListAutoPaging(ctx, anthropic.ModelListParams{Limit: anthropic.Int(1000)})
	seen := map[string]bool{}
	var ids []string
	for pager.Next() {
		id := strings.TrimSpace(pager.Current().ID)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if err := pager.Err(); err != nil {
		return nil, claudeError(err)
	}
	return ids, nil
}
