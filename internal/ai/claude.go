// SPDX-License-Identifier: MIT

package ai

// This file translates the app's OpenAI-shaped requests and replies to and from
// Anthropic's Messages API (Claude). It builds SDK parameter values and reads SDK
// response values but performs no I/O, so every rule here is unit-tested natively.
//
// The request shape is deliberately the same for every Claude model: thinking is
// left unset (adaptive by default), no temperature is sent, tools use
// tool_choice auto, effort is always explicit, and JSON replies are requested via
// output_config.format. The only per-model switch is the refusal fallback, which
// is sent only to models the registry marks as supporting it.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/monstercameron/CashFlux/internal/aiprovider"
)

// Stop reasons Claude reports that need their own explanation. They are matched
// by EmptyReplyMessage alongside the OpenAI finish reasons.
const (
	StopRefusal       = "refusal"
	StopMaxTokens     = "max_tokens"
	StopPauseTurn     = "pause_turn"
	StopContextWindow = "model_context_window_exceeded"
)

// claudeMaxTokens is the output allowance for every Claude call. Claude's
// thinking is always on and counts against max_tokens, so an allowance sized
// for the answer alone (the 4096 the importer asks OpenAI for) would cut replies
// off. Calls are streamed, so a large allowance carries no timeout risk, and only
// the tokens actually produced are billed.
const claudeMaxTokens = 32000

// claudeMaxPauseResumes caps how many times a paused server-tool turn (web
// search) is resumed before giving up with an explanation.
const claudeMaxPauseResumes = 4

// claudeAttachment is a file sent alongside the last user message: an image or a
// PDF, as a data: URL.
type claudeAttachment struct {
	PDF     bool
	DataURL string
}

// claudeCall is one provider-neutral request, already resolved to Claude terms.
type claudeCall struct {
	Model      string
	Messages   []Message
	Tools      []Tool
	Effort     string
	Schema     json.RawMessage // set for a JSON reply constrained to this schema
	WebSearch  bool
	MaxTokens  int
	Attachment *claudeAttachment
}

// structured reports whether the call asked for a schema-constrained JSON reply.
func (c claudeCall) structured() bool { return len(c.Schema) > 0 }

// IsClaudeBaseURL reports whether a base URL is Anthropic's API, which is how the
// transport tells a Claude route from an OpenAI-compatible one. The settings
// resolver hands Claude calls exactly this URL.
func IsClaudeBaseURL(baseURL string) bool {
	if strings.TrimSpace(baseURL) == "" {
		return false
	}
	p, ok := aiprovider.ForBaseURL(baseURL)
	return ok && p.ID == aiprovider.ProviderAnthropic
}

// ClaudeBaseURL is the Anthropic API base URL the settings resolver hands to the
// transport when Claude is the selected provider.
func ClaudeBaseURL() string {
	p, _ := aiprovider.Get(aiprovider.ProviderAnthropic)
	return p.BaseURL
}

// claudeEffort maps the app's thinking level onto Claude's effort. Claude Opus
// 5.5's API default is medium and Sonnet 5.5's is high, so the level is always
// sent explicitly; anything unrecognised becomes medium.
func claudeEffort(level string) anthropic.BetaOutputConfigEffort {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "low":
		return anthropic.BetaOutputConfigEffortLow
	case "high":
		return anthropic.BetaOutputConfigEffortHigh
	default:
		return anthropic.BetaOutputConfigEffortMedium
	}
}

// buildClaudeParams turns a call into the SDK's request parameters.
func buildClaudeParams(c claudeCall) (anthropic.BetaMessageNewParams, error) {
	model := strings.TrimSpace(c.Model)
	if model == "" {
		return anthropic.BetaMessageNewParams{}, errors.New("Choose a Claude model in Settings first.")
	}
	system, msgs, err := claudeConversation(c.Messages, c.Attachment)
	if err != nil {
		return anthropic.BetaMessageNewParams{}, err
	}
	maxTokens := claudeMaxTokens
	if c.MaxTokens > maxTokens {
		maxTokens = c.MaxTokens
	}
	params := anthropic.BetaMessageNewParams{
		Model:        anthropic.Model(model),
		MaxTokens:    int64(maxTokens),
		Messages:     msgs,
		OutputConfig: anthropic.BetaOutputConfigParam{Effort: claudeEffort(c.Effort)},
	}
	if system != "" {
		params.System = []anthropic.BetaTextBlockParam{{Text: system}}
	}
	if c.structured() {
		schema, err := claudeSchema(c.Schema)
		if err != nil {
			return anthropic.BetaMessageNewParams{}, err
		}
		params.OutputConfig.Format = anthropic.BetaJSONOutputFormatParam{Schema: schema}
	}
	tools, err := claudeToolDefs(c.Tools)
	if err != nil {
		return anthropic.BetaMessageNewParams{}, err
	}
	if c.WebSearch {
		tools = append(tools, anthropic.BetaToolUnionParam{OfWebSearchTool20260318: &anthropic.BetaWebSearchTool20260318Param{}})
	}
	if len(tools) > 0 {
		params.Tools = tools
		params.ToolChoice = anthropic.BetaToolChoiceUnionParam{OfAuto: &anthropic.BetaToolChoiceAutoParam{}}
	}
	applyClaudeFallback(&params)
	return params, nil
}

// applyClaudeFallback opts a request into Anthropic's server-side refusal
// fallback when, and only when, the registry marks the model as supporting it: a
// policy decline is then re-served by Anthropic's recommended fallback model
// inside the same call instead of ending the conversation. Every other model is
// left untouched. This is the one place the request shape depends on the model.
func applyClaudeFallback(params *anthropic.BetaMessageNewParams) {
	if !aiprovider.SupportsRefusalFallback(aiprovider.ProviderAnthropic, string(params.Model)) {
		return
	}
	params.Betas = append(params.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
	params.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
}

// claudeConversation converts the app's chat history into Claude's shape: every
// system message is joined into the top-level system prompt, consecutive tool
// results become ONE user message of tool_result blocks, and assistant turns are
// rebuilt from their text and tool calls. Assistant turns of the turn in
// progress (after the last user message) replay their raw content blocks
// verbatim, thinking included, because Claude requires them unchanged inside a
// tool loop. Earlier turns are sent without their thinking: the history is
// trimmed and the system context rebuilt between turns, which would invalidate
// those blocks anyway. attachment, when set, joins the last user message.
func claudeConversation(messages []Message, attachment *claudeAttachment) (string, []anthropic.BetaMessageParam, error) {
	var system []string
	lastUser := -1
	for i, m := range messages {
		if m.Role == RoleUser {
			lastUser = i
		}
	}
	var out []anthropic.BetaMessageParam
	var pendingResults []anthropic.BetaContentBlockParamUnion
	flushResults := func() {
		if len(pendingResults) > 0 {
			out = append(out, anthropic.NewBetaUserMessage(pendingResults...))
			pendingResults = nil
		}
	}
	for i, m := range messages {
		switch m.Role {
		case RoleSystem:
			if s := strings.TrimSpace(m.Content); s != "" {
				system = append(system, s)
			}
		case RoleTool:
			content := m.Content
			if strings.TrimSpace(content) == "" {
				content = "(no output)"
			}
			pendingResults = append(pendingResults, anthropic.NewBetaToolResultBlock(m.ToolCallID, content, false))
		case RoleAssistant:
			flushResults()
			blocks, err := claudeAssistantBlocks(m, i > lastUser)
			if err != nil {
				return "", nil, err
			}
			if len(blocks) > 0 {
				out = append(out, anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}})
			}
		default: // user
			flushResults()
			var blocks []anthropic.BetaContentBlockParamUnion
			if i == lastUser && attachment != nil {
				block, err := claudeAttachmentBlock(*attachment)
				if err != nil {
					return "", nil, err
				}
				blocks = append(blocks, block)
			}
			if strings.TrimSpace(m.Content) != "" {
				blocks = append(blocks, anthropic.NewBetaTextBlock(m.Content))
			}
			if len(blocks) > 0 {
				out = append(out, anthropic.NewBetaUserMessage(blocks...))
			}
		}
	}
	flushResults()
	if len(out) == 0 {
		return "", nil, errors.New("There is nothing to send to Claude yet.")
	}
	return strings.Join(system, "\n\n"), out, nil
}

// claudeAssistantBlocks rebuilds one assistant turn. With replay set and raw
// blocks available, the blocks Claude returned are sent back verbatim (after the
// fallback echo rule); otherwise the turn is rebuilt from its text and tool calls.
func claudeAssistantBlocks(m Message, replay bool) ([]anthropic.BetaContentBlockParamUnion, error) {
	if replay && len(m.ClaudeRaw) > 0 {
		var blocks []anthropic.BetaContentBlockParamUnion
		for _, raw := range claudeEchoBlocks(m.ClaudeRaw) {
			var block anthropic.BetaContentBlockUnion
			if err := json.Unmarshal(raw, &block); err != nil {
				return nil, fmt.Errorf("ai: replay a Claude reply: %w", err)
			}
			blocks = append(blocks, block.ToParam())
		}
		return blocks, nil
	}
	var blocks []anthropic.BetaContentBlockParamUnion
	if strings.TrimSpace(m.Content) != "" {
		blocks = append(blocks, anthropic.NewBetaTextBlock(m.Content))
	}
	for _, call := range m.ToolCalls {
		blocks = append(blocks, anthropic.NewBetaToolUseBlock(call.ID, claudeToolInput(call.Function.Arguments), call.Function.Name))
	}
	return blocks, nil
}

// claudeToolInput turns a tool call's argument string back into the JSON object
// Claude expects, using an empty object when the string isn't valid JSON.
func claudeToolInput(arguments string) json.RawMessage {
	arguments = strings.TrimSpace(arguments)
	if arguments == "" || !json.Valid([]byte(arguments)) {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(arguments)
}

// claudeBlockType reads the "type" of a raw content block.
func claudeBlockType(raw json.RawMessage) string {
	var head struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	_ = json.Unmarshal(raw, &head)
	return head.Type
}

// lastClaudeFallback returns the index of the last "fallback" block, or -1. The
// blocks before it were written by a model that declined part-way through.
func lastClaudeFallback(blocks []json.RawMessage) int {
	last := -1
	for i, raw := range blocks {
		if claudeBlockType(raw) == "fallback" {
			last = i
		}
	}
	return last
}

// claudeEchoBlocks applies Anthropic's rule for echoing a turn that fell back
// mid-output: before the last fallback block, thinking, redacted thinking,
// tool_use and server-tool blocks are dropped (text is kept), and the fallback
// block itself stays exactly where it was. A turn with no fallback is returned
// unchanged.
func claudeEchoBlocks(blocks []json.RawMessage) []json.RawMessage {
	last := lastClaudeFallback(blocks)
	if last < 0 {
		return blocks
	}
	out := make([]json.RawMessage, 0, len(blocks))
	for i, raw := range blocks {
		if i < last && claudeBlockType(raw) != "text" && claudeBlockType(raw) != "fallback" {
			continue
		}
		out = append(out, raw)
	}
	return out
}

// claudeToolDefs converts the app's OpenAI-style function tools into Claude tool
// definitions, carrying the parameter schema across unchanged.
func claudeToolDefs(tools []Tool) ([]anthropic.BetaToolUnionParam, error) {
	out := make([]anthropic.BetaToolUnionParam, 0, len(tools))
	for _, t := range tools {
		schema := anthropic.BetaToolInputSchemaParam{}
		note := ""
		if len(t.Function.Parameters) > 0 {
			var fields map[string]any
			if err := json.Unmarshal(t.Function.Parameters, &fields); err != nil {
				return nil, fmt.Errorf("ai: tool %s has an unreadable schema: %w", t.Function.Name, err)
			}
			if props, ok := fields["properties"]; ok {
				schema.Properties = props
			}
			if req, ok := fields["required"].([]any); ok {
				for _, r := range req {
					if s, ok := r.(string); ok {
						schema.Required = append(schema.Required, s)
					}
				}
			}
			delete(fields, "type")
			delete(fields, "properties")
			delete(fields, "required")
			note = claudeTopLevelAlternatives(fields)
			if len(fields) > 0 {
				schema.ExtraFields = fields
			}
		}
		tool := anthropic.BetaToolParam{Name: t.Function.Name, InputSchema: schema}
		if d := strings.TrimSpace(strings.TrimSpace(t.Function.Description) + " " + note); d != "" {
			tool.Description = anthropic.String(d)
		}
		out = append(out, anthropic.BetaToolUnionParam{OfTool: &tool})
	}
	return out, nil
}

// claudeTopLevelAlternatives removes the anyOf, oneOf and allOf keywords from
// the top level of a tool's input schema, which Claude rejects there, and
// returns a sentence for the tool's description that states the same rule. The
// app's tools validate their own input, so the rule still holds when the model
// misses it. A branch that only lists required fields reads as "Provide at
// least one of: a, b." (anyOf), "Provide exactly one of: a, b." (oneOf) or
// "Provide all of: a, b." (allOf); any other branch is dropped without a note.
func claudeTopLevelAlternatives(fields map[string]any) string {
	var notes []string
	for _, kw := range []struct{ key, lead string }{
		{"anyOf", "Provide at least one of: "},
		{"oneOf", "Provide exactly one of: "},
		{"allOf", "Provide all of: "},
	} {
		branches, ok := fields[kw.key].([]any)
		if !ok {
			if _, present := fields[kw.key]; present {
				delete(fields, kw.key)
			}
			continue
		}
		delete(fields, kw.key)
		var names []string
		for _, b := range branches {
			branch, ok := b.(map[string]any)
			if !ok {
				continue
			}
			req, _ := branch["required"].([]any)
			var group []string
			for _, r := range req {
				if s, ok := r.(string); ok {
					group = append(group, s)
				}
			}
			if len(group) > 0 {
				names = append(names, strings.Join(group, " and "))
			}
		}
		if len(names) > 0 {
			notes = append(notes, kw.lead+strings.Join(names, ", ")+".")
		}
	}
	return strings.Join(notes, " ")
}

// claudeUnsupportedSchemaKeys are JSON Schema keywords structured outputs reject.
// The app's schemas are shared with OpenAI, so they are stripped for Claude; the
// caller still validates the decoded reply.
var claudeUnsupportedSchemaKeys = []string{
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minLength", "maxLength", "maxItems", "uniqueItems",
}

// claudeSchema prepares a JSON Schema for output_config.format: unsupported
// keywords are removed, minItems above 1 is dropped, and every object schema with
// properties is closed with additionalProperties:false as Claude requires.
func claudeSchema(raw json.RawMessage) (map[string]any, error) {
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("ai: the reply format is unreadable: %w", err)
	}
	cleanClaudeSchema(schema)
	return schema, nil
}

func cleanClaudeSchema(node any) {
	switch v := node.(type) {
	case map[string]any:
		for _, k := range claudeUnsupportedSchemaKeys {
			delete(v, k)
		}
		if n, ok := v["minItems"].(float64); ok && n > 1 {
			delete(v, "minItems")
		}
		if _, hasProps := v["properties"]; hasProps {
			if _, set := v["additionalProperties"]; !set {
				v["additionalProperties"] = false
			}
		}
		for _, child := range v {
			cleanClaudeSchema(child)
		}
	case []any:
		for _, child := range v {
			cleanClaudeSchema(child)
		}
	}
}

// claudeImageTypes are the image formats Claude accepts.
var claudeImageTypes = map[string]anthropic.BetaBase64ImageSourceMediaType{
	"image/jpeg": anthropic.BetaBase64ImageSourceMediaTypeImageJPEG,
	"image/jpg":  anthropic.BetaBase64ImageSourceMediaTypeImageJPEG,
	"image/png":  anthropic.BetaBase64ImageSourceMediaTypeImagePNG,
	"image/gif":  anthropic.BetaBase64ImageSourceMediaTypeImageGIF,
	"image/webp": anthropic.BetaBase64ImageSourceMediaTypeImageWebP,
}

// splitDataURL splits "data:<type>;base64,<data>" into its media type and its
// base64 payload, checking the payload decodes.
func splitDataURL(dataURL string) (mediaType, data string, err error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(dataURL), "data:")
	if !ok {
		return "", "", errors.New("Claude needs the file itself, not a link to it.")
	}
	meta, payload, ok := strings.Cut(rest, ",")
	if !ok || !strings.HasSuffix(strings.ToLower(meta), ";base64") {
		return "", "", errors.New("The file couldn't be read. Try choosing it again.")
	}
	mediaType = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(meta, ";base64"), ";BASE64"))
	if _, err := base64.StdEncoding.DecodeString(payload); err != nil {
		return "", "", errors.New("The file couldn't be read. Try choosing it again.")
	}
	return mediaType, payload, nil
}

// claudeAttachmentBlock builds the image or PDF content block for a data: URL.
func claudeAttachmentBlock(a claudeAttachment) (anthropic.BetaContentBlockParamUnion, error) {
	mediaType, data, err := splitDataURL(a.DataURL)
	if err != nil {
		return anthropic.BetaContentBlockParamUnion{}, err
	}
	if a.PDF || mediaType == "application/pdf" {
		if mediaType != "application/pdf" {
			return anthropic.BetaContentBlockParamUnion{}, errors.New("Claude can only read PDF documents here. Choose a PDF and try again.")
		}
		return anthropic.BetaContentBlockParamUnion{OfDocument: &anthropic.BetaRequestDocumentBlockParam{
			Source: anthropic.BetaRequestDocumentBlockSourceUnionParam{OfBase64: &anthropic.BetaBase64PDFSourceParam{Data: data}},
		}}, nil
	}
	kind, ok := claudeImageTypes[mediaType]
	if !ok {
		return anthropic.BetaContentBlockParamUnion{}, errors.New("Claude can read JPEG, PNG, GIF and WebP pictures. Save the picture in one of those formats and try again.")
	}
	return anthropic.BetaContentBlockParamUnion{OfImage: &anthropic.BetaImageBlockParam{
		Source: anthropic.BetaImageBlockParamSourceUnion{OfBase64: &anthropic.BetaBase64ImageSourceParam{Data: data, MediaType: kind}},
	}}, nil
}

// claudeUsage folds Claude's token accounting into the app's Usage. Cache reads
// and cache writes are input the request was billed for, so they are counted as
// prompt tokens (priced at the input rate — a cautious estimate). When a call ran
// more than one attempt (a refusal fallback or a server-tool loop), the
// per-attempt iterations are the source of truth and are summed.
func claudeUsage(u anthropic.BetaUsage) Usage {
	var in, out int64
	if len(u.Iterations) > 0 {
		for _, it := range u.Iterations {
			in += it.InputTokens + it.CacheReadInputTokens + it.CacheCreationInputTokens
			out += it.OutputTokens
		}
	} else {
		in = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
		out = u.OutputTokens
	}
	return Usage{PromptTokens: int(in), CompletionTokens: int(out), TotalTokens: int(in + out)}
}

// addUsage sums two usages (used across resumed turns).
func addUsage(a, b Usage) Usage {
	return Usage{
		PromptTokens:     a.PromptTokens + b.PromptTokens,
		CompletionTokens: a.CompletionTokens + b.CompletionTokens,
		TotalTokens:      a.TotalTokens + b.TotalTokens,
	}
}

// claudeReply reads a finished Claude response into the app's Message. It checks
// the stop reason before reading any content: a refusal is always an error, even
// with partial text on the stream; a reply cut off at max_tokens is an error for
// JSON replies and tool calls (both would be incomplete) and is otherwise kept,
// like OpenAI's "length"; and an answer with neither text nor tool calls is
// explained rather than passed on blank. Tool calls are read only from blocks
// after the last fallback block, since earlier ones belong to a model that
// declined. raw is every content block as Claude sent it, kept on the message for
// verbatim replay inside a tool loop.
func claudeReply(stop string, raw []json.RawMessage, structured bool) (Message, error) {
	msg := Message{Role: RoleAssistant, ClaudeRaw: raw}
	start := lastClaudeFallback(raw) + 1
	var text strings.Builder
	for i, b := range raw {
		var block struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if err := json.Unmarshal(b, &block); err != nil {
			return Message{}, fmt.Errorf("ai: could not read Claude's reply: %w", err)
		}
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
		case "tool_use":
			if i < start {
				continue
			}
			args := string(block.Input)
			if strings.TrimSpace(args) == "" || args == "null" {
				args = "{}"
			}
			msg.ToolCalls = append(msg.ToolCalls, ToolCall{ID: block.ID, Type: "function", Function: FunctionCall{Name: block.Name, Arguments: args}})
		}
	}
	msg.Content = text.String()
	hasText := strings.TrimSpace(msg.Content) != ""
	switch stop {
	case StopRefusal, StopPauseTurn, StopContextWindow:
		return Message{}, errors.New(EmptyReplyMessage(stop))
	case StopMaxTokens:
		if structured || len(msg.ToolCalls) > 0 || !hasText {
			return Message{}, errors.New(EmptyReplyMessage(stop))
		}
	}
	if !hasText && len(msg.ToolCalls) == 0 {
		return Message{}, errors.New(EmptyReplyMessage(stop))
	}
	return msg, nil
}

// ClaudeErrorMessage turns an error from the Anthropic SDK into a short,
// plain-English, actionable message. A rejected key reads "Your Claude API key
// was rejected", which IsAuthError recognises.
func ClaudeErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		detail := claudeErrorDetail(apiErr)
		switch status := apiErr.StatusCode; {
		case status == 401:
			return "Your Claude API key was rejected. Check it in Settings → AI."
		case status == 402:
			return "Your Anthropic account is out of credit. Add credit at console.anthropic.com, then try again."
		case status == 403:
			return "Anthropic refused this request — your key may not have access to this model. Pick another model in Settings → AI."
		case status == 404:
			return "Anthropic couldn't find that Claude model. Pick a different model in Settings → AI."
		case status == 413:
			return "That is too large for Claude to read in one go. Try a smaller file or fewer pages."
		case status == 429:
			return "Anthropic is rate-limiting requests. Wait a few seconds and try again."
		case status == 529:
			return "Claude is busy right now. Try again in a moment."
		case status >= 500:
			return "Anthropic is having server trouble. Try again in a moment."
		case status == 400 && detail != "":
			return "Claude rejected the request: " + detail
		case detail != "":
			return detail
		default:
			return fmt.Sprintf("Anthropic returned an unexpected error (HTTP %d).", status)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "The AI request took too long. Please try again."
	}
	return "Couldn't reach Anthropic. Check your internet connection and try again."
}

// claudeErrorDetail extracts Anthropic's error message from an API error body.
func claudeErrorDetail(apiErr *anthropic.Error) string {
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if raw := apiErr.RawJSON(); raw != "" {
		if json.Unmarshal([]byte(raw), &body) == nil {
			return strings.TrimSpace(body.Error.Message)
		}
	}
	return ""
}
