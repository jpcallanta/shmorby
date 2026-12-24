package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"shmorby/internal/config"
)

// openaiProvider sends requests to the OpenAI API.
type openaiProvider struct {
	model  string
	client *openAIClient
	cfg    config.Config
}

// Returns a new OpenAI provider with the given timeout.
//
// The base URL is normalized by the selected platform: the OpenAI
// preset strips a trailing /v1, and Azure strips /openai/v1.
func newOpenAIProvider(
	baseURL, apiKey, orgID, model string,
	timeoutSec int,
	cfg config.Config,
) *openaiProvider {
	timeout := time.Duration(timeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	platform := openAIPlatformFor(cfg)

	return &openaiProvider{
		model: model,
		client: newOpenAIClient(
			platform, baseURL, apiKey, timeout,
			func() http.Header {
				if orgID == "" ||
					platform.organizationHeader == "" {

					return nil
				}
				header := make(http.Header)
				header.Set(platform.organizationHeader, orgID)

				return header
			},
		),
		cfg: cfg,
	}
}

// Returns the provider name "openai".
func (p *openaiProvider) Name() string {
	return "openai"
}

// Rejects tool requests that cannot use the selected Chat Completions API.
func (p *openaiProvider) checkToolTransport(
	model string, tools []ToolDef,
) error {
	if len(tools) == 0 || openAITransportFor(p.cfg, model) != openAIAPIChat {

		return nil
	}

	if openAIToolsModeFor(model) == openAIToolsResponsesOnly {

		return &OpenAIToolCapabilityError{
			Model:     model,
			Transport: "chat/completions",
		}
	}

	return nil
}

// Builds a Chat Completions request, including automatic reasoning effort.
func (p *openaiProvider) chatRequestBody(
	req ChatRequest, stream bool,
) openaiRequest {
	body := openaiRequest{
		Model:           req.Model,
		Messages:        buildOpenAIMessages(req),
		Tools:           buildOpenAITools(capOpenAITools(req.Tools)),
		Stream:          stream,
		ReasoningEffort: openAIReasoningEffort(p.cfg, req.Model),
	}

	if stream {
		body.StreamOptions = &streamOptions{IncludeUsage: true}
	}

	if body.ReasoningEffort == "" && len(req.Tools) > 0 &&
		openAIToolsModeFor(req.Model) == openAIToolsEffortNone {
		body.ReasoningEffort = "none"
	}

	if req.MaxTokens > 0 {
		if IsReasoningModel(req.Model) {
			body.MaxCompletionTokens = req.MaxTokens
		} else {
			body.MaxTokens = req.MaxTokens
		}
	}

	return body
}

// Sends a chat request to OpenAI and returns the parsed response.
func (p *openaiProvider) Chat(
	ctx context.Context, req ChatRequest,
) (ChatResponse, error) {
	model := req.Model
	if model == "" {
		model = p.model
	}
	req.Model = model
	if err := p.checkToolTransport(model, req.Tools); err != nil {
		return ChatResponse{}, err
	}
	if openAITransportFor(p.cfg, model) == openAIAPIResponses {
		return p.responsesChat(ctx, req)
	}

	body := p.chatRequestBody(req, false)
	cr, err := doChatCompletions(ctx, p.client, model, body)
	if err != nil {

		return ChatResponse{}, fmt.Errorf("openai chat: %w", err)
	}

	return cr, nil
}

// Sends a streaming chat request and returns a channel of StreamEvents.
func (p *openaiProvider) ChatStream(
	ctx context.Context, req ChatRequest,
) (<-chan StreamEvent, error) {
	model := req.Model
	if model == "" {
		model = p.model
	}
	req.Model = model
	if err := p.checkToolTransport(model, req.Tools); err != nil {
		return nil, err
	}
	if openAITransportFor(p.cfg, model) == openAIAPIResponses {
		return p.responsesChatStream(ctx, req)
	}

	body := p.chatRequestBody(req, true)
	events, err := doChatCompletionsStream(ctx, p.client, model, body)
	if err != nil {

		return nil, fmt.Errorf("openai chat: %w", err)
	}

	return events, nil
}

// Sends a non-streaming Chat Completions request using the supplied
// client.
func doChatCompletions(
	ctx context.Context,
	client *openAIClient,
	model string,
	body openaiRequest,
) (ChatResponse, error) {
	var resp openaiResponse
	if err := client.doJSON(
		ctx, openAITransportChat, model, body, &resp,
	); err != nil {

		return ChatResponse{}, err
	}

	return parseOpenAIResponse(resp)
}

// Starts a streamed Chat Completions request using the supplied
// client.
func doChatCompletionsStream(
	ctx context.Context,
	client *openAIClient,
	model string,
	body openaiRequest,
) (<-chan StreamEvent, error) {
	httpResp, err := client.postStream(
		ctx, openAITransportChat, model, body,
	)
	if err != nil {

		return nil, err
	}

	events := make(chan StreamEvent)
	go readChatSSEStream(ctx, httpResp.Body, events)

	return events, nil
}

// Reads chat-completion events and emits internal stream events.
func readChatSSEStream(
	ctx context.Context,
	body io.ReadCloser,
	events chan<- StreamEvent,
) {
	defer close(events)
	err := scanSSE(ctx, body, func(_ string, data string) bool {
		if data == "[DONE]" {
			events <- StreamEvent{Type: "done", Done: true}

			return false
		}

		var chunk openaiStreamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			events <- StreamEvent{
				Type:  "error",
				Delta: fmt.Sprintf("parse error: %v", err),
			}

			return false
		}

		// Final usage chunks can have no choices.
		if len(chunk.Choices) == 0 {
			if chunk.Usage != nil {
				events <- StreamEvent{
					Type: "usage",
					Content: fmt.Sprintf(
						`{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}`,
						chunk.Usage.PromptTokens,
						chunk.Usage.CompletionTokens,
						chunk.Usage.TotalTokens,
					),
				}
			}

			return true
		}
		delta := chunk.Choices[0].Delta
		finish := chunk.Choices[0].FinishReason
		if delta.Content != nil && *delta.Content != "" {
			events <- StreamEvent{
				Type: "text", Delta: *delta.Content,
			}
		}
		// Keep reasoning separate from assistant text.
		if delta.Reasoning != nil && *delta.Reasoning != "" {
			events <- StreamEvent{
				Type: "reasoning", Delta: *delta.Reasoning,
			}
		}
		for _, tc := range delta.ToolCalls {
			args := tc.Function.Arguments
			events <- StreamEvent{
				Type: "tool-call", ToolID: tc.ID,
				Tool: tc.Function.Name, Content: args,
			}
		}
		if finish != "" {
			events <- StreamEvent{Type: "done", Done: true}

			return false
		}

		return true
	})
	if err != nil {
		events <- StreamEvent{
			Type:  "error",
			Delta: fmt.Sprintf("stream read error: %v", err),
		}
	}
}

// Fetches model info from the platform's models endpoint.
func (p *openaiProvider) fetchModelInfo(
	ctx context.Context, model string,
) (ModelInfo, error) {
	// The real OpenAI /v1/models/{model} endpoint does NOT return
	// context_length or max_context_length. The struct fields will
	// always decode to 0. We check them for forward-compat with
	// any future API change, then fall back to the builtin registry.
	var resp struct {
		Data struct {
			ContextLength    int `json:"context_length"`
			MaxContextLength int `json:"max_context_length"`
		} `json:"data"`
	}
	if err := p.client.getJSON(
		ctx, p.client.platform.modelsPath+"/"+model, &resp,
	); err != nil {
		if cw, ok := matchOpenAIContextWindow(model); ok &&
			modelNameMatches(bareOpenAIModel(model), "gpt-6") {
			mot, _ := matchOpenAIMaxOutputTokens(model)
			keys := []string{model, bareOpenAIModel(model)}
			for _, key := range keys {
				if override, ok := p.cfg.Models[key]; ok {
					if override.ContextWindow > 0 {
						cw = override.ContextWindow
					}
					if override.MaxOutputTokens > 0 {
						mot = override.MaxOutputTokens
					}
					break
				}
			}
			supportsTools, toolCalling := openAIToolCallingInfo(p.cfg, model)
			return ModelInfo{
				ContextWindow:   cw,
				MaxOutputTokens: mot,
				SupportsTools:   supportsTools,
				ToolCalling:     toolCalling,
			}, nil
		}
		return ModelInfo{}, err
	}

	cw := resp.Data.ContextLength
	if cw == 0 {
		cw = resp.Data.MaxContextLength
	}
	if cw == 0 {
		cw, _ = matchOpenAIContextWindow(model)
	}
	if cw == 0 {
		// Return error so FetchModelInfo falls through to config
		// override → ErrModelInfoFallback instead of silently
		// caching 8192 as authoritative.
		return ModelInfo{}, fmt.Errorf(
			"model %q context length unknown", model,
		)
	}

	// Populate MaxOutputTokens from the registry so the output cap
	// is applied automatically without requiring a config override.
	_mot, _ := matchOpenAIMaxOutputTokens(model)

	supportsTools, toolCalling := openAIToolCallingInfo(p.cfg, model)

	return ModelInfo{
		ContextWindow:   cw,
		MaxOutputTokens: _mot,
		SupportsTools:   supportsTools,
		ToolCalling:     toolCalling,
	}, nil
}

// Returns model info via FetchModelInfo with provider config.
func (p *openaiProvider) ModelInfo(
	ctx context.Context, model string,
) (ModelInfo, error) {
	if model == "" {
		model = p.model
	}
	info, err := FetchModelInfo(ctx, p, model, p.cfg)
	info.SupportsTools, info.ToolCalling = openAIToolCallingInfo(p.cfg, model)

	return info, err
}

// Fetches available models from the platform's models endpoint. The
// list API returns no capability metadata, so only IDs are populated.
func (p *openaiProvider) ListModels(
	ctx context.Context, _ string,
) ([]ModelSummary, error) {
	var resp struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := p.client.getJSON(
		ctx, p.client.platform.modelsPath, &resp,
	); err != nil {
		return nil, err
	}

	models := make([]ModelSummary, len(resp.Data))
	for i, m := range resp.Data {
		models[i] = ModelSummary{ID: m.ID}
	}

	return models, nil
}

// Known context windows for OpenAI models.
// The /v1/models API does not return context_length, so we maintain
// this map as our source of truth.
//
// Snapshot/date-stamped model IDs (e.g. gpt-4o-mini-2024-07-18)
// resolve via the longest registry key that is a prefix of the
// requested name — see matchOpenAIContextWindow.
//
// Values verified against OpenAI platform docs (2026-12-07):
// https://platform.openai.com/docs/models
var openAIModelContextWindows = map[string]int{
	"gpt-6":         1050000,
	"gpt-6-sol":     1050000,
	"gpt-6-luna":    1050000,
	"gpt-6-astra":   1050000,
	"gpt-6.1-sol":   1050000,
	"gpt-6.1-terra": 1050000,
	"gpt-6.2-astra": 1050000,
	"gpt-6.2-sol":   1050000,

	// GPT-5.6 series — current flagship (Aug 2026)
	"gpt-5.6-sol":   1050000,
	"gpt-5.6-terra": 1050000,
	"gpt-5.6-luna":  1050000,

	// GPT-5.5 / 5.4 series — 1M context window
	// (272K was the long-context pricing tier, NOT the window)
	"gpt-5.5":     1050000,
	"gpt-5.5-pro": 1050000,
	"gpt-5.4":     1050000,
	"gpt-5.4-pro": 1050000,

	// GPT-5.4 mini/nano — 400K context (272K max input)
	"gpt-5.4-mini": 400000,
	"gpt-5.4-nano": 400000,

	// GPT-5.3 codex — 400K context (estimated)
	"gpt-5.3-codex":       400000,
	"gpt-5.3-codex-spark": 400000,

	// GPT-5.2 / 5.1 — 400K context
	"gpt-5.2":      400000,
	"gpt-5.1":      400000,
	"gpt-5.1-mini": 400000,

	// GPT-5 — 272K context (correct)
	"gpt-5":      272000,
	"gpt-5-nano": 272000,

	// GPT-4.1 (1M context)
	"gpt-4.1":      1048576,
	"gpt-4.1-mini": 1048576,
	"gpt-4.1-nano": 1048576,

	// GPT-4o / o-series
	"o1":           200000,
	"o1-mini":      128000,
	"o1-preview":   128000,
	"o3":           200000,
	"o3-mini":      200000,
	"o4-mini":      200000,
	"o4-mini-high": 200000,
	"gpt-4o":       128000,
	"gpt-4o-mini":  128000,
	"gpt-4o-audio": 128000,

	// GPT-4 Turbo / Legacy
	"gpt-4-turbo":         128000,
	"gpt-4-turbo-preview": 128000,
	"gpt-4":               8192,
	"gpt-4-32k":           32768,

	// GPT-3.5 Turbo
	"gpt-3.5-turbo":     16385,
	"gpt-3.5-turbo-16k": 16385,
}

// Known max output tokens for OpenAI models.
// Used to populate ModelInfo.MaxOutputTokens so the output cap
// is applied automatically (previously only set via config override).
var openAIModelMaxOutputTokens = map[string]int{
	"gpt-6":         128000,
	"gpt-6-sol":     128000,
	"gpt-6-luna":    128000,
	"gpt-6-astra":   128000,
	"gpt-6.1-sol":   128000,
	"gpt-6.1-terra": 128000,
	"gpt-6.2-astra": 128000,
	"gpt-6.2-sol":   128000,

	// GPT-5.6 / 5.5 / 5.4 — 128K max output
	"gpt-5.6-sol":   128000,
	"gpt-5.6-terra": 128000,
	"gpt-5.6-luna":  128000,
	"gpt-5.5":       128000,
	"gpt-5.5-pro":   128000,
	"gpt-5.4":       128000,
	"gpt-5.4-pro":   128000,
	"gpt-5.4-mini":  128000,
	"gpt-5.4-nano":  128000,
	"gpt-5.3-codex": 128000,
	"gpt-5.2":       128000,
	"gpt-5.1":       128000,
	"gpt-5.1-mini":  128000,
	"gpt-5":         128000,
	"gpt-5-nano":    128000,

	// GPT-4.1 — 32K max output
	"gpt-4.1":      32768,
	"gpt-4.1-mini": 32768,
	"gpt-4.1-nano": 32768,

	// o-series — 32K max output (o1/o3); 65K (o1-mini, o3-mini, o4-mini)
	"o1":      32768,
	"o1-mini": 65536,
	"o3":      32768,
	"o3-mini": 65536,
	"o4-mini": 65536,

	// GPT-4o — 16K max output
	"gpt-4o":      16384,
	"gpt-4o-mini": 16384,

	// GPT-4 Turbo — 4K max output
	"gpt-4-turbo": 4096,
	"gpt-4":       4096,

	// GPT-3.5 Turbo — 4K max output
	"gpt-3.5-turbo": 4096,
}

// matchOpenAIMaxOutputTokens returns the known max output tokens
// for a model using the same prefix-matching logic as
// matchOpenAIContextWindow.
func matchOpenAIMaxOutputTokens(model string) (int, bool) {
	if mot, ok := openAIModelMaxOutputTokens[model]; ok {
		return mot, true
	}

	best := 0
	bestMOT := 0
	found := false
	for key, mot := range openAIModelMaxOutputTokens {
		if len(key) <= best || len(key) >= len(model) {
			continue
		}
		if !strings.HasPrefix(model, key) {
			continue
		}
		if c := model[len(key)]; c != '-' && c != '.' && c != '_' {
			continue
		}
		best = len(key)
		bestMOT = mot
		found = true
	}
	return bestMOT, found
}

// modelContextWindowsByPlatform maps a platform name to its model
// context-window table. Shared OpenAI model IDs fall back through
// matchModelContextWindow after the platform-specific table is checked.
var modelContextWindowsByPlatform = map[string]map[string]int{
	opencodeZenPlatform.name: zenModelContextWindows,
}

// matchModelContextWindow returns the known context window for a
// model on the given platform. Registered non-OpenAI platforms fall
// back to exact OpenAI IDs shared with that platform.
func matchModelContextWindow(platform, model string) (int, bool) {
	table, known := modelContextWindowsByPlatform[platform]
	if !known {

		return 0, false
	}

	if cw, ok := matchModelContextWindowTable(table, model); ok {

		return cw, true
	}

	cw, ok := openAIModelContextWindows[model]

	return cw, ok
}

// matchModelContextWindowTable returns a context window from table.
// An exact key wins; otherwise the longest key that is a prefix of
// the model ending at a name boundary (dash, dot, or underscore) is
// used, so snapshot IDs resolve to their base model.
func matchModelContextWindowTable(
	table map[string]int, model string,
) (int, bool) {
	if cw, ok := table[model]; ok {

		return cw, true
	}

	best := 0
	bestCW := 0
	found := false
	for key, cw := range table {
		if len(key) <= best || len(key) >= len(model) {
			continue
		}
		if !strings.HasPrefix(model, key) {
			continue
		}
		if c := model[len(key)]; c != '-' && c != '.' && c != '_' {
			continue
		}
		best = len(key)
		bestCW = cw
		found = true
	}

	return bestCW, found
}

// matchOpenAIContextWindow returns the known context window for an
// OpenAI model using longest-prefix matching.
func matchOpenAIContextWindow(model string) (int, bool) {
	return matchModelContextWindowTable(
		openAIModelContextWindows, model,
	)
}

// Streaming chunk from OpenAI SSE response.
type openaiStreamChunk struct {
	Choices []openaiStreamChoice `json:"choices"`
	Usage   *openaiUsage         `json:"usage,omitempty"`
}

type openaiStreamChoice struct {
	Delta        openaiStreamDelta `json:"delta"`
	FinishReason string            `json:"finish_reason"`
}

type openaiStreamDelta struct {
	Content   *string            `json:"content"`
	Reasoning *string            `json:"reasoning"`
	ToolCalls []openaiStreamTool `json:"tool_calls"`
}

type openaiStreamTool struct {
	ID       string                   `json:"id"`
	Type     string                   `json:"type"`
	Function openaiStreamToolFunction `json:"function"`
}

type openaiStreamToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
