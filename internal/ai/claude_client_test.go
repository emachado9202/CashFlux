// SPDX-License-Identifier: MIT

package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// fakeBlock is one content block a fake Claude streams back.
type fakeBlock struct {
	Type      string // text | thinking | tool_use | server_tool_use
	Text      string // text, split into deltas on "|"
	Signature string // thinking
	ID, Name  string // tool_use
	Input     string // tool_use input JSON
}

// fakeReply is one streamed response.
type fakeReply struct {
	Status int    // non-2xx sends Body as an error response
	Body   string // error body
	Blocks []fakeBlock
	Stop   string
	In     int
	Out    int
}

// sse renders a reply as Anthropic's server-sent event stream.
func (r fakeReply) sse() string {
	var b strings.Builder
	emit := func(event string, data any) {
		raw, _ := json.Marshal(data)
		fmt.Fprintf(&b, "event: %s\ndata: %s\n\n", event, raw)
	}
	emit("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5",
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": r.In, "output_tokens": 0},
	}})
	for i, blk := range r.Blocks {
		var start map[string]any
		switch blk.Type {
		case "text":
			start = map[string]any{"type": "text", "text": ""}
		case "thinking":
			start = map[string]any{"type": "thinking", "thinking": "", "signature": ""}
		case "tool_use", "server_tool_use":
			start = map[string]any{"type": blk.Type, "id": blk.ID, "name": blk.Name, "input": map[string]any{}}
		}
		emit("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": start})
		switch blk.Type {
		case "text":
			for _, part := range strings.Split(blk.Text, "|") {
				emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "text_delta", "text": part}})
			}
		case "thinking":
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "signature_delta", "signature": blk.Signature}})
		case "tool_use", "server_tool_use":
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": blk.Input}})
		}
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
	}
	emit("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": r.Stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": r.Out}})
	emit("message_stop", map[string]any{"type": "message_stop"})
	return b.String()
}

// fakeClaude is an httptest server that plays back replies in order and records
// every request.
type fakeClaude struct {
	t       *testing.T
	mu      sync.Mutex
	replies []fakeReply
	bodies  []map[string]any
	headers []http.Header
	srv     *httptest.Server
}

func newFakeClaude(t *testing.T, replies ...fakeReply) *fakeClaude {
	f := &fakeClaude{t: t, replies: replies}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeClaude) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = append(f.headers, r.Header.Clone())
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"claude-opus-5-5","type":"model","display_name":"Claude Opus 5.5","created_at":"2026-01-01T00:00:00Z"},{"id":"claude-sonnet-5-5","type":"model","display_name":"Claude Sonnet 5.5","created_at":"2026-01-01T00:00:00Z"}],"has_more":false,"first_id":"claude-opus-5-5","last_id":"claude-sonnet-5-5"}`)
		return
	}
	if r.URL.Path != "/v1/messages" {
		f.t.Errorf("unexpected path %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	var body map[string]any
	raw, _ := io.ReadAll(r.Body)
	if err := json.Unmarshal(raw, &body); err != nil {
		f.t.Errorf("request body is not JSON: %v", err)
	}
	f.bodies = append(f.bodies, body)
	if len(f.replies) == 0 {
		f.t.Errorf("unexpected extra request")
		http.Error(w, "no more replies", http.StatusInternalServerError)
		return
	}
	reply := f.replies[0]
	f.replies = f.replies[1:]
	if reply.Status >= 300 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(reply.Status)
		io.WriteString(w, reply.Body)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	io.WriteString(w, reply.sse())
}

func (f *fakeClaude) client() claudeClient {
	return newClaudeClient("sk-ant-test", f.srv.URL, option.WithMaxRetries(0))
}

func TestClaudeClientPlainChatStreams(t *testing.T) {
	f := newFakeClaude(t, fakeReply{
		Blocks: []fakeBlock{{Type: "thinking", Signature: "sig"}, {Type: "text", Text: "Your |spending |is fine."}},
		Stop:   "end_turn", In: 120, Out: 30,
	})
	var deltas []string
	msg, usage, err := f.client().send(context.Background(), claudeCall{
		Model:    "claude-opus-5-5",
		Messages: []Message{{Role: RoleSystem, Content: "be kind"}, {Role: RoleUser, Content: "How am I doing?"}},
	}, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "Your spending is fine." {
		t.Errorf("content = %q", msg.Content)
	}
	if strings.Join(deltas, "") != msg.Content || len(deltas) != 3 {
		t.Errorf("deltas = %q", deltas)
	}
	if usage != (Usage{PromptTokens: 120, CompletionTokens: 30, TotalTokens: 150}) {
		t.Errorf("usage = %+v", usage)
	}
	h := f.headers[0]
	if h.Get("Authorization") != "Bearer sk-ant-test" {
		t.Errorf("the key must be sent on every request, got authorization %q", h.Get("Authorization"))
	}
	if h.Get("Anthropic-Dangerous-Direct-Browser-Access") != "true" {
		t.Error("browser access header missing")
	}
	if !strings.Contains(h.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("anthropic-beta = %q, want the fallback beta for Opus 5.5", h.Get("Anthropic-Beta"))
	}
	body := f.bodies[0]
	if body["stream"] != true || body["fallbacks"] != "default" {
		t.Errorf("body = %v", body)
	}
	if _, ok := body["thinking"]; ok {
		t.Error("thinking must be left unset")
	}
}

func TestClaudeClientStructuredOutput(t *testing.T) {
	f := newFakeClaude(t, fakeReply{Blocks: []fakeBlock{{Type: "text", Text: `{"items":|[1,2]}`}}, Stop: "end_turn", In: 10, Out: 5})
	schema := json.RawMessage(`{"type":"object","properties":{"items":{"type":"array","items":{"type":"integer"}}},"required":["items"]}`)
	msg, _, err := f.client().send(context.Background(), claudeCall{Model: "claude-sonnet-5-5", Effort: "low", Schema: schema,
		Messages: []Message{{Role: RoleUser, Content: "list"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Items []int }
	if err := json.Unmarshal([]byte(msg.Content), &got); err != nil || len(got.Items) != 2 {
		t.Fatalf("reply %q did not decode: %v", msg.Content, err)
	}
	oc := f.bodies[0]["output_config"].(map[string]any)
	if oc["effort"] != "low" || oc["format"].(map[string]any)["type"] != "json_schema" {
		t.Errorf("output_config = %v", oc)
	}
}

func TestClaudeClientToolRoundTripReplaysThinking(t *testing.T) {
	f := newFakeClaude(t,
		fakeReply{Blocks: []fakeBlock{
			{Type: "thinking", Signature: "sig-abc"},
			{Type: "tool_use", ID: "toolu_1", Name: "sum_spending", Input: `{"month":"2026-12"}`},
			{Type: "tool_use", ID: "toolu_2", Name: "sum_income", Input: `{}`},
		}, Stop: "tool_use", In: 50, Out: 20},
		fakeReply{Blocks: []fakeBlock{{Type: "text", Text: "You spent $900."}}, Stop: "end_turn", In: 80, Out: 10},
	)
	c := f.client()
	tools := []Tool{
		FunctionTool("sum_spending", "Total spending", json.RawMessage(`{"type":"object","properties":{"month":{"type":"string"}}}`)),
		FunctionTool("sum_income", "Total income", json.RawMessage(`{"type":"object","properties":{}}`)),
	}
	history := []Message{{Role: RoleUser, Content: "What did I spend?"}}
	first, _, err := c.send(context.Background(), claudeCall{Model: "claude-opus-5-5", Tools: tools, Messages: history}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !WantsTools(first) || len(first.ToolCalls) != 2 || first.ToolCalls[0].Function.Arguments != `{"month":"2026-12"}` {
		t.Fatalf("first turn = %+v", first)
	}
	history = append(history, first,
		ToolResultMessage("toolu_1", "sum_spending", "900"),
		ToolResultMessage("toolu_2", "sum_income", "3000"))
	second, _, err := c.send(context.Background(), claudeCall{Model: "claude-opus-5-5", Tools: tools, Messages: history}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if second.Content != "You spent $900." {
		t.Errorf("second = %q", second.Content)
	}
	msgs := f.bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("second request has %d messages, want user, assistant, user", len(msgs))
	}
	assistant := msgs[1].(map[string]any)["content"].([]any)
	thinking := assistant[0].(map[string]any)
	if thinking["type"] != "thinking" || thinking["signature"] != "sig-abc" {
		t.Errorf("thinking block not replayed verbatim: %v", thinking)
	}
	if call := assistant[1].(map[string]any); call["type"] != "tool_use" || call["id"] != "toolu_1" {
		t.Errorf("tool_use block not replayed: %v", call)
	}
	results := msgs[2].(map[string]any)
	if results["role"] != "user" {
		t.Errorf("tool results role = %v", results["role"])
	}
	blocks := results["content"].([]any)
	if len(blocks) != 2 || blocks[0].(map[string]any)["tool_use_id"] != "toolu_1" || blocks[1].(map[string]any)["tool_use_id"] != "toolu_2" {
		t.Errorf("tool results must be one user message: %v", blocks)
	}
}

func TestClaudeClientRejectedKey(t *testing.T) {
	f := newFakeClaude(t, fakeReply{Status: 401, Body: `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`})
	_, _, err := f.client().send(context.Background(), claudeCall{Model: "claude-opus-5-5", Messages: []Message{{Role: RoleUser, Content: "hi"}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "key was rejected") {
		t.Fatalf("err = %v, want a plain-English rejected-key message", err)
	}
	if !IsAuthError(err.Error()) {
		t.Error("the message must be recognised as an auth error")
	}
}

func TestClaudeClientRefusalAfterPartialText(t *testing.T) {
	f := newFakeClaude(t, fakeReply{Blocks: []fakeBlock{{Type: "text", Text: "Sure, here|"}}, Stop: "refusal", In: 10, Out: 3})
	var streamed string
	_, usage, err := f.client().send(context.Background(), claudeCall{Model: "claude-opus-5-5", Messages: []Message{{Role: RoleUser, Content: "x"}}},
		func(d string) { streamed += d })
	if err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("err = %v, want the refusal explained", err)
	}
	if streamed == "" {
		t.Error("the partial text should still have streamed before the refusal")
	}
	if usage.TotalTokens != 13 {
		t.Errorf("a refused call still reports its usage for the spend meter, got %+v", usage)
	}
}

func TestClaudeClientResumesPausedTurn(t *testing.T) {
	f := newFakeClaude(t,
		fakeReply{Blocks: []fakeBlock{{Type: "server_tool_use", ID: "srvtoolu_1", Name: "web_search", Input: `{"query":"rates"}`}}, Stop: "pause_turn", In: 30, Out: 5},
		fakeReply{Blocks: []fakeBlock{{Type: "text", Text: "Rates are 4%."}}, Stop: "end_turn", In: 40, Out: 8},
	)
	msg, usage, err := f.client().send(context.Background(), claudeCall{Model: "claude-opus-5-5", WebSearch: true, Messages: []Message{{Role: RoleUser, Content: "rates?"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "Rates are 4%." {
		t.Errorf("content = %q", msg.Content)
	}
	if usage.TotalTokens != 83 {
		t.Errorf("usage across both rounds = %+v", usage)
	}
	msgs := f.bodies[1]["messages"].([]any)
	if len(msgs) != 2 || msgs[1].(map[string]any)["role"] != "assistant" {
		t.Errorf("the paused turn must be re-sent unchanged as an assistant message, got %v", msgs)
	}
}

func TestClaudeClientListModels(t *testing.T) {
	f := newFakeClaude(t)
	ids, err := f.client().listModels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(ids, ",") != "claude-opus-5-5,claude-sonnet-5-5" {
		t.Errorf("ids = %v", ids)
	}
}

func TestClaudeClientCancelledStaysQuiet(t *testing.T) {
	f := newFakeClaude(t, fakeReply{Blocks: []fakeBlock{{Type: "text", Text: "hi"}}, Stop: "end_turn"})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := f.client().send(ctx, claudeCall{Model: "claude-opus-5-5", Messages: []Message{{Role: RoleUser, Content: "x"}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("err = %v, want the cancellation passed through for the caller to ignore", err)
	}
}
