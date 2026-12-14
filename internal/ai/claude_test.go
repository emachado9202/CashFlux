// SPDX-License-Identifier: MIT

package ai

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// paramsJSON marshals SDK params into a generic map for assertions.
func paramsJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return m
}

func TestBuildClaudeParamsRequestShape(t *testing.T) {
	cases := []struct {
		name         string
		call         claudeCall
		wantEffort   string
		wantFallback bool
	}{
		{"main model, default effort, fallback", claudeCall{Model: "claude-opus-5-5", Messages: []Message{{Role: RoleUser, Content: "hi"}}}, "medium", true},
		{"fast model at low effort", claudeCall{Model: "claude-sonnet-5-5", Effort: "low", Messages: []Message{{Role: RoleUser, Content: "hi"}}}, "low", true},
		{"free-text model gets no fallback", claudeCall{Model: "claude-future-9", Effort: "high", Messages: []Message{{Role: RoleUser, Content: "hi"}}}, "high", false},
		{"unknown effort becomes medium", claudeCall{Model: "claude-opus-5-5", Effort: "extreme", Messages: []Message{{Role: RoleUser, Content: "hi"}}}, "medium", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := buildClaudeParams(c.call)
			if err != nil {
				t.Fatal(err)
			}
			m := paramsJSON(t, p)
			for _, banned := range []string{"thinking", "temperature", "top_p", "top_k"} {
				if _, ok := m[banned]; ok {
					t.Errorf("request must not carry %q: %v", banned, m[banned])
				}
			}
			oc, _ := m["output_config"].(map[string]any)
			if oc["effort"] != c.wantEffort {
				t.Errorf("effort = %v, want %s", oc["effort"], c.wantEffort)
			}
			if m["max_tokens"].(float64) < claudeMaxTokens {
				t.Errorf("max_tokens = %v, want at least %d", m["max_tokens"], claudeMaxTokens)
			}
			_, hasFallback := m["fallbacks"]
			if hasFallback != c.wantFallback {
				t.Errorf("fallbacks present = %v, want %v (%v)", hasFallback, c.wantFallback, m["fallbacks"])
			}
			if c.wantFallback {
				if m["fallbacks"] != "default" {
					t.Errorf("fallbacks = %v, want \"default\"", m["fallbacks"])
				}
				if len(p.Betas) != 1 || p.Betas[0] != anthropic.AnthropicBetaServerSideFallback2026_07_01 {
					t.Errorf("betas = %v, want the server-side fallback beta", p.Betas)
				}
			} else if len(p.Betas) != 0 {
				t.Errorf("betas = %v, want none", p.Betas)
			}
		})
	}
}

func TestBuildClaudeParamsToolsAndJSON(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","minimum":0}},"required":["n"]}`)
	p, err := buildClaudeParams(claudeCall{
		Model:    "claude-opus-5-5",
		Messages: []Message{{Role: RoleSystem, Content: "be brief"}, {Role: RoleUser, Content: "hi"}},
		Tools:    []Tool{FunctionTool("look", "Look something up", json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"}},"required":["q"],"additionalProperties":false}`))},
		Schema:   schema,
	})
	if err != nil {
		t.Fatal(err)
	}
	m := paramsJSON(t, p)
	if tc, _ := m["tool_choice"].(map[string]any); tc["type"] != "auto" {
		t.Errorf("tool_choice = %v, want auto", m["tool_choice"])
	}
	sys, _ := m["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["text"] != "be brief" {
		t.Errorf("system = %v, want the top-level system prompt", m["system"])
	}
	tools, _ := m["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("tools = %v", m["tools"])
	}
	tool := tools[0].(map[string]any)
	in := tool["input_schema"].(map[string]any)
	if tool["name"] != "look" || in["type"] != "object" || in["additionalProperties"] != false {
		t.Errorf("tool = %v", tool)
	}
	if req, _ := in["required"].([]any); len(req) != 1 || req[0] != "q" {
		t.Errorf("required = %v", in["required"])
	}
	format := m["output_config"].(map[string]any)["format"].(map[string]any)
	if format["type"] != "json_schema" {
		t.Errorf("format type = %v", format["type"])
	}
	fs := format["schema"].(map[string]any)
	if fs["additionalProperties"] != false {
		t.Errorf("object schema must be closed: %v", fs)
	}
	if n := fs["properties"].(map[string]any)["n"].(map[string]any); n["minimum"] != nil {
		t.Errorf("unsupported keyword kept: %v", n)
	}
}

func TestBuildClaudeParamsWebSearch(t *testing.T) {
	p, err := buildClaudeParams(claudeCall{Model: "claude-opus-5-5", WebSearch: true, Messages: []Message{{Role: RoleUser, Content: "news"}}})
	if err != nil {
		t.Fatal(err)
	}
	tools := paramsJSON(t, p)["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["type"] != "web_search_20260318" {
		t.Errorf("tools = %v, want the web search server tool", tools)
	}
}

func TestBuildClaudeParamsNeedsAModel(t *testing.T) {
	if _, err := buildClaudeParams(claudeCall{Messages: []Message{{Role: RoleUser, Content: "x"}}}); err == nil {
		t.Fatal("a blank model was accepted")
	}
}

func TestClaudeConversationShape(t *testing.T) {
	thinking := json.RawMessage(`{"type":"thinking","thinking":"","signature":"sig-current"}`)
	toolUse := json.RawMessage(`{"type":"tool_use","id":"call_2","name":"look","input":{"q":"rent"}}`)
	msgs := []Message{
		{Role: RoleSystem, Content: "rules"},
		{Role: RoleUser, Content: "first question"},
		// An earlier turn: replayed from text + tool calls, without its thinking.
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_1", Type: "function", Function: FunctionCall{Name: "look", Arguments: `{"q":"food"}`}}},
			ClaudeRaw: []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"","signature":"sig-old"}`)}},
		{Role: RoleTool, ToolCallID: "call_1", Content: "42"},
		{Role: RoleAssistant, Content: "Food is 42."},
		{Role: RoleSystem, Content: "late context"},
		{Role: RoleUser, Content: "second question"},
		// The turn in progress: replayed verbatim.
		{Role: RoleAssistant, ToolCalls: []ToolCall{{ID: "call_2"}}, ClaudeRaw: []json.RawMessage{thinking, toolUse}},
		{Role: RoleTool, ToolCallID: "call_2", Content: "900"},
		{Role: RoleTool, ToolCallID: "call_3", Content: ""},
	}
	system, out, err := claudeConversation(msgs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if system != "rules\n\nlate context" {
		t.Errorf("system = %q", system)
	}
	b, _ := json.Marshal(out)
	var got []struct {
		Role    string           `json:"role"`
		Content []map[string]any `json:"content"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	roles := []string{}
	for _, m := range got {
		roles = append(roles, m.Role)
	}
	want := []string{"user", "assistant", "user", "assistant", "user", "assistant", "user"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if s := string(b); strings.Contains(s, "sig-old") {
		t.Error("an earlier turn's thinking was replayed")
	}
	current := got[5].Content
	if len(current) != 2 || current[0]["type"] != "thinking" || current[0]["signature"] != "sig-current" || current[1]["type"] != "tool_use" {
		t.Errorf("current turn not replayed verbatim: %v", current)
	}
	results := got[6].Content
	if len(results) != 2 || results[0]["type"] != "tool_result" || results[0]["tool_use_id"] != "call_2" || results[1]["tool_use_id"] != "call_3" {
		t.Errorf("tool results must share one user message: %v", results)
	}
	if earlier := got[1].Content; len(earlier) != 1 || earlier[0]["type"] != "tool_use" || earlier[0]["input"].(map[string]any)["q"] != "food" {
		t.Errorf("earlier tool call rebuilt wrong: %v", earlier)
	}
}

func TestClaudeConversationAttachment(t *testing.T) {
	png := "data:image/png;base64,iVBORw0KGgo="
	_, out, err := claudeConversation([]Message{{Role: RoleUser, Content: "read this"}}, &claudeAttachment{DataURL: png})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(out)
	s := string(b)
	if !strings.Contains(s, `"type":"image"`) || !strings.Contains(s, `"media_type":"image/png"`) || !strings.Contains(s, `"data":"iVBORw0KGgo="`) {
		t.Errorf("image block missing: %s", s)
	}
	_, out, err = claudeConversation([]Message{{Role: RoleUser, Content: "read"}}, &claudeAttachment{PDF: true, DataURL: "data:application/pdf;base64,JVBERi0="})
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(out)
	if s := string(b); !strings.Contains(s, `"type":"document"`) || !strings.Contains(s, `"media_type":"application/pdf"`) {
		t.Errorf("pdf block missing: %s", s)
	}
}

func TestClaudeAttachmentErrors(t *testing.T) {
	cases := map[string]claudeAttachment{
		"unsupported image": {DataURL: "data:image/heic;base64,AAAA"},
		"pdf flag on image": {PDF: true, DataURL: "data:image/png;base64,AAAA"},
		"remote link":       {DataURL: "https://example.com/a.png"},
		"not base64":        {DataURL: "data:image/png;base64,***"},
	}
	for name, a := range cases {
		if _, err := claudeAttachmentBlock(a); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClaudeConversationNeedsContent(t *testing.T) {
	if _, _, err := claudeConversation([]Message{{Role: RoleSystem, Content: "only rules"}}, nil); err == nil {
		t.Fatal("a conversation with nothing to send was accepted")
	}
}

func TestClaudeEchoBlocksAppliesTheFallbackRule(t *testing.T) {
	blocks := []json.RawMessage{
		json.RawMessage(`{"type":"thinking","thinking":"","signature":"a"}`),
		json.RawMessage(`{"type":"text","text":"partial"}`),
		json.RawMessage(`{"type":"tool_use","id":"t1","name":"x","input":{}}`),
		json.RawMessage(`{"type":"fallback","from":{"model":"claude-opus-5-5"},"to":{"model":"claude-opus-5"}}`),
		json.RawMessage(`{"type":"thinking","thinking":"","signature":"b"}`),
		json.RawMessage(`{"type":"tool_use","id":"t2","name":"x","input":{}}`),
	}
	got := claudeEchoBlocks(blocks)
	types := []string{}
	for _, b := range got {
		types = append(types, claudeBlockType(b))
	}
	if want := "text,fallback,thinking,tool_use"; strings.Join(types, ",") != want {
		t.Errorf("echoed %v, want %s", types, want)
	}
	plain := blocks[:3]
	if len(claudeEchoBlocks(plain)) != 3 {
		t.Error("a turn without a fallback must be echoed unchanged")
	}
	msg, err := claudeReply("tool_use", blocks, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "t2" {
		t.Errorf("tool calls before the fallback must be ignored: %+v", msg.ToolCalls)
	}
}

func TestClaudeSchemaCleaning(t *testing.T) {
	got, err := claudeSchema(json.RawMessage(`{"type":"object","properties":{
		"rows":{"type":"array","minItems":3,"maxItems":9,"items":{"type":"object","properties":{"name":{"type":"string","maxLength":5},"n":{"type":"number","maximum":3}}}},
		"one":{"type":"array","minItems":1,"items":{"type":"string"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(got)
	s := string(b)
	for _, banned := range []string{"maxItems", "maxLength", "maximum", `"minItems":3`} {
		if strings.Contains(s, banned) {
			t.Errorf("schema still has %s: %s", banned, s)
		}
	}
	if !strings.Contains(s, `"minItems":1`) {
		t.Errorf("minItems 1 is supported and should stay: %s", s)
	}
	if strings.Count(s, `"additionalProperties":false`) != 2 {
		t.Errorf("both object schemas must be closed: %s", s)
	}
	if _, err := claudeSchema(json.RawMessage(`{`)); err == nil {
		t.Error("an unreadable schema was accepted")
	}
}

func TestClaudeUsage(t *testing.T) {
	top := anthropic.BetaUsage{InputTokens: 100, CacheReadInputTokens: 50, CacheCreationInputTokens: 25, OutputTokens: 40}
	if got := claudeUsage(top); got != (Usage{PromptTokens: 175, CompletionTokens: 40, TotalTokens: 215}) {
		t.Errorf("top-level usage = %+v", got)
	}
	multi := top
	multi.Iterations = anthropic.BetaIterationsUsage{
		{InputTokens: 10, OutputTokens: 0, Type: "message"},
		{InputTokens: 20, CacheReadInputTokens: 5, OutputTokens: 30, Type: "fallback_message"},
	}
	if got := claudeUsage(multi); got != (Usage{PromptTokens: 35, CompletionTokens: 30, TotalTokens: 65}) {
		t.Errorf("iteration usage = %+v", got)
	}
}

func TestClaudeReplyStopReasons(t *testing.T) {
	text := []json.RawMessage{json.RawMessage(`{"type":"thinking","thinking":"","signature":"s"}`), json.RawMessage(`{"type":"text","text":"Hello"}`)}
	tool := []json.RawMessage{json.RawMessage(`{"type":"tool_use","id":"c1","name":"look","input":{"q":1}}`)}
	empty := []json.RawMessage{}
	cases := []struct {
		name       string
		stop       string
		raw        []json.RawMessage
		structured bool
		wantErr    string
		wantText   string
	}{
		{"plain answer", "end_turn", text, false, "", "Hello"},
		{"tool call", "tool_use", tool, false, "", ""},
		{"refusal with partial text", "refusal", text, false, "declined", ""},
		{"refusal before output", "refusal", empty, false, "declined", ""},
		{"cut off chat keeps text", "max_tokens", text, false, "", "Hello"},
		{"cut off JSON is an error", "max_tokens", text, true, "ran out of room", ""},
		{"cut off tool call is an error", "max_tokens", tool, false, "ran out of room", ""},
		{"pause after resumes", "pause_turn", text, false, "web search", ""},
		{"context window", "model_context_window_exceeded", text, false, "too long", ""},
		{"empty end turn", "end_turn", empty, false, "finished without", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			msg, err := claudeReply(c.stop, c.raw, c.structured)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want one mentioning %q", err, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if msg.Content != c.wantText {
				t.Errorf("content = %q, want %q", msg.Content, c.wantText)
			}
			if len(msg.ClaudeRaw) != len(c.raw) {
				t.Errorf("raw blocks not kept for replay")
			}
		})
	}
	msg, _ := claudeReply("tool_use", tool, false)
	if len(msg.ToolCalls) != 1 || msg.ToolCalls[0].Function.Arguments != `{"q":1}` || msg.ToolCalls[0].Function.Name != "look" {
		t.Errorf("tool call = %+v", msg.ToolCalls)
	}
}

func TestClaudeErrorMessage(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{401, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, "Claude API key was rejected"},
		{402, `{"type":"error","error":{"type":"billing_error","message":"no credit"}}`, "out of credit"},
		{404, `{"type":"error","error":{"type":"not_found_error","message":"model"}}`, "couldn't find"},
		{429, `{}`, "rate-limiting"},
		{529, `{}`, "busy"},
		{500, `{}`, "server trouble"},
		{400, `{"type":"error","error":{"type":"invalid_request_error","message":"bad thing"}}`, "Claude rejected the request: bad thing"},
	}
	for _, c := range cases {
		apiErr := &anthropic.Error{StatusCode: c.status, Response: &http.Response{StatusCode: c.status}}
		if err := apiErr.UnmarshalJSON([]byte(c.body)); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		if got := ClaudeErrorMessage(apiErr); !strings.Contains(got, c.want) {
			t.Errorf("status %d: %q, want it to mention %q", c.status, got, c.want)
		}
	}
	if !IsAuthError(ClaudeErrorMessage(&anthropic.Error{StatusCode: 401})) {
		t.Error("a rejected Claude key must count as an auth error")
	}
	if got := ClaudeErrorMessage(errors.New("dial tcp: no route")); !strings.Contains(got, "Couldn't reach Anthropic") {
		t.Errorf("network error = %q", got)
	}
}

func TestIsClaudeBaseURL(t *testing.T) {
	cases := map[string]bool{
		"https://api.anthropic.com":  true,
		"https://api.anthropic.com/": true,
		ClaudeBaseURL():              true,
		"https://api.openai.com/v1":  false,
		"":                           false,
		"http://localhost:11434/v1":  false,
	}
	for in, want := range cases {
		if got := IsClaudeBaseURL(in); got != want {
			t.Errorf("IsClaudeBaseURL(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestClaudeCostEstimates(t *testing.T) {
	u := Usage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000}
	cases := []struct {
		model string
		want  float64
		ok    bool
	}{
		{"claude-opus-5-5", 24, true},
		{"claude-sonnet-5-5", 12, true},
		{"claude-hand-typed-next", 24, true}, // priced at the most expensive known Claude model
		{"mystery-model", 0, false},
	}
	for _, c := range cases {
		got, ok := EstimateCostUSD(c.model, u)
		if ok != c.ok || got != c.want {
			t.Errorf("EstimateCostUSD(%q) = %v, %v; want %v, %v", c.model, got, ok, c.want, c.ok)
		}
	}
}

func TestClaudeModelsGroupAsReasoning(t *testing.T) {
	if GroupModelID("claude-opus-5-5") != ModelGroupReasoning {
		t.Error("Claude models must not be filed under 'may not work for chat'")
	}
	if !ReasoningModel("claude-sonnet-5-5") {
		t.Error("Claude models take a thinking level")
	}
}

// TestOpenAIBodyUnchangedByOptionsPath proves that moving the smart features to
// SendChatWithOptions does not change what OpenAI receives: the resolver passes
// empty options for OpenAI, which must build exactly SendChat's body.
func TestOpenAIBodyUnchangedByOptionsPath(t *testing.T) {
	msgs := []Message{{Role: RoleSystem, Content: "be brief"}, {Role: RoleUser, Content: "hi"}}
	for _, model := range []string{"gpt-5.4-mini", "gpt-5.5", "gpt-4o-mini"} {
		plain, err := BuildRequest(model, msgs, 0)
		if err != nil {
			t.Fatal(err)
		}
		withOpts, err := BuildRequestWithOptions(model, msgs, ChatOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if string(plain) != string(withOpts) {
			t.Errorf("%s: bodies differ\n plain: %s\n opts:  %s", model, plain, withOpts)
		}
	}
}

func TestClaudeToolDefsMoveTopLevelAlternativesIntoTheDescription(t *testing.T) {
	cases := []struct {
		name, schema, wantNote string
	}{
		{"anyOf", `{"type":"object","properties":{"a":{"type":"string"},"b":{"type":"string"}},"anyOf":[{"required":["a"]},{"required":["b"]}]}`, "Provide at least one of: a, b."},
		{"oneOf", `{"type":"object","properties":{"a":{"type":"string"}},"oneOf":[{"required":["a"]},{"required":["b","c"]}]}`, "Provide exactly one of: a, b and c."},
		{"allOf without required", `{"type":"object","properties":{"a":{"type":"string"}},"allOf":[{"properties":{"a":{"minLength":1}}}]}`, ""},
		{"none", `{"type":"object","properties":{"a":{"type":"string"}},"additionalProperties":false}`, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defs, err := claudeToolDefs([]Tool{FunctionTool("pick", "Pick one.", json.RawMessage(tc.schema))})
			if err != nil {
				t.Fatalf("claudeToolDefs: %v", err)
			}
			raw, err := json.Marshal(defs[0])
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			var got struct {
				Description string         `json:"description"`
				InputSchema map[string]any `json:"input_schema"`
			}
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			for _, k := range []string{"anyOf", "oneOf", "allOf"} {
				if _, ok := got.InputSchema[k]; ok {
					t.Fatalf("input_schema still has top-level %s: %s", k, raw)
				}
			}
			want := "Pick one."
			if tc.wantNote != "" {
				want += " " + tc.wantNote
			}
			if got.Description != want {
				t.Fatalf("description = %q, want %q", got.Description, want)
			}
			if tc.name == "none" && got.InputSchema["additionalProperties"] != false {
				t.Fatalf("other schema keywords must stay: %s", raw)
			}
		})
	}
}
