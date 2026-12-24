package llm

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"shmorby/internal/config"
)

const (
	zenModelPrefix = "opencode/"
	goModelPrefix  = "opencode-go/"
)

// Provides the picker value for Go subscription models.
const OpenCodeGoPlatform = "opencode-go"

// Reports whether model selects the Go subscription route.
func IsOpenCodeGoModel(model string) bool {
	return strings.HasPrefix(model, goModelPrefix)
}

// Returns model with the Go route prefix applied.
func OpenCodeGoModelID(model string) string {
	model = strings.TrimPrefix(model, goModelPrefix)
	model = strings.TrimPrefix(model, zenModelPrefix)
	return goModelPrefix + model
}

// Returns model with the Go route prefix removed.
func OpenCodeZenModelID(model string) string {
	return strings.TrimPrefix(model, goModelPrefix)
}

// Reports when a Zen model cannot use tools on forced Chat Completions.
type OpencodeZenToolCapabilityError struct {
	Model string
}

// Formats a capability error with the selected model and transport.
func (e *OpencodeZenToolCapabilityError) Error() string {

	return fmt.Sprintf(
		"opencode_zen: model %q cannot call tools on "+
			"/v1/chat/completions; set opencode_zen.api to "+
			"auto or responses",
		e.Model,
	)
}

// Validates the opencode_zen transport setting.
func validateOpencodeZenConfig(cfg config.Config) error {
	if err := validateAPIValue(
		"opencode_zen.api", cfg.OpencodeZen.API,
	); err != nil {

		return err
	}

	if err := validateModelAPIs(cfg); err != nil {

		return err
	}

	return validateModelReasoningEfforts(cfg)
}

// Selects the configured or automatic transport for a Zen or Go model.
func zenTransportFor(
	cfg config.Config, model string,
) openAITransport {
	api := cfg.OpencodeZen.API
	if override := modelAPI(cfg, model); override != "" {
		api = override
	}

	return resolveOpenAITransport(
		api,
		openAIToolsModeFor(model) == openAIToolsResponsesOnly,
	)
}

// Returns a Zen model ID without its route prefix.
func normalizeZenModelID(model string) string {
	model = strings.TrimPrefix(model, goModelPrefix)

	return strings.TrimPrefix(model, zenModelPrefix)
}

// opencodeZenProvider sends requests to the OpencodeZen API.
type opencodeZenProvider struct {
	model     string
	client    *openAIClient
	cfg       config.Config
	sessionID string
}

// Returns a new OpencodeZen provider with a 120s HTTP client timeout.
func newOpencodeZenProvider(
	baseURL, apiKey, model string,
	cfg config.Config,
) *opencodeZenProvider {
	provider := &opencodeZenProvider{
		model: model,
		cfg:   cfg,
	}
	provider.client = newOpenAIClient(
		opencodeZenPlatform, baseURL, apiKey, 120*time.Second,
		provider.zenSessionHeader,
	)

	return provider
}

// Returns the provider name "opencode_zen".
func (o *opencodeZenProvider) Name() string {
	return "opencode_zen"
}

// SetSessionID stores the conversation session ID for the
// X-Opencode-Session header. Must be called before Chat or ModelInfo
// requests. The empty string disables the header.
func (o *opencodeZenProvider) SetSessionID(id string) {
	o.sessionID = id
}

// zenSessionHeader returns an http.Header containing the
// X-Opencode-Session value when set, or nil otherwise.
func (o *opencodeZenProvider) zenSessionHeader() http.Header {
	if o.sessionID == "" {
		return nil
	}
	return http.Header{"X-Opencode-Session": {o.sessionID}}
}

// Rejects Go inference requests without the required session header.
func (o *opencodeZenProvider) requireGoSession(model string) error {
	if strings.HasPrefix(model, goModelPrefix) && o.sessionID == "" {

		return fmt.Errorf(
			"opencode_zen: %s models require X-Opencode-Session; "+
				"no session ID is set",
			goModelPrefix,
		)
	}

	return nil
}

// Rejects tool requests that cannot use forced Chat Completions.
func (o *opencodeZenProvider) checkToolTransport(
	model string, tools []ToolDef,
) error {
	if len(tools) == 0 ||
		zenTransportFor(o.cfg, model) == openAITransportResponses {

		return nil
	}

	if openAIToolsModeFor(model) == openAIToolsResponsesOnly {

		return &OpencodeZenToolCapabilityError{Model: model}
	}

	return nil
}

// resolveModel returns the effective base URL and stripped model name
// based on the model prefix:
//
//	opencode-go/<name> → baseURL/go + <name>  (Go subscription endpoint)
//	opencode/<name>    → baseURL     + <name>  (Zen pay-as-you-go endpoint)
//	<name>             → baseURL     + <name>
//	                       (unprefixed, backwards compatible)
func (o *opencodeZenProvider) resolveModel(model string) (baseURL, effectiveModel string) {
	baseURL = o.client.baseURL

	if strings.HasPrefix(model, goModelPrefix) {
		return strings.TrimRight(baseURL, "/") + "/go",
			o.client.platform.normalizeModel(model)
	}

	if strings.HasPrefix(model, zenModelPrefix) {
		return baseURL, o.client.platform.normalizeModel(model)
	}

	return baseURL, o.client.platform.normalizeModel(model)
}

// Sends a chat request to OpencodeZen and returns the parsed response.
func (o *opencodeZenProvider) Chat(
	ctx context.Context, req ChatRequest,
) (ChatResponse, error) {
	model := req.Model
	if model == "" {
		model = o.model
	}

	if err := o.requireGoSession(model); err != nil {
		return ChatResponse{}, err
	}

	if err := o.checkToolTransport(model, req.Tools); err != nil {
		return ChatResponse{}, err
	}

	baseURL, effectiveModel := o.resolveModel(model)

	if zenTransportFor(o.cfg, model) == openAITransportResponses {
		return doResponsesChat(
			ctx, o.client.withBaseURL(baseURL), effectiveModel, req,
			modelReasoningEffort(o.cfg, model),
		)
	}

	body := zenChatRequestBody(effectiveModel, req, false)
	cr, err := doChatCompletions(
		ctx, o.client.withBaseURL(baseURL), effectiveModel, body,
	)
	if err != nil {

		return ChatResponse{}, fmt.Errorf("opencode_zen chat: %w", err)
	}

	return cr, nil
}

// Builds a Chat Completions request for Zen or Go.
func zenChatRequestBody(
	effectiveModel string, req ChatRequest, stream bool,
) openaiRequest {
	body := openaiRequest{
		Model:    effectiveModel,
		Messages: buildOpenAIMessages(req),
		Tools:    buildOpenAITools(req.Tools),
		Stream:   stream,
	}

	if stream {
		body.StreamOptions = &streamOptions{IncludeUsage: true}
	}

	// Reasoning models (o-series, gpt-5.x) require
	// max_completion_tokens; legacy models use max_tokens.
	if req.MaxTokens > 0 {
		if IsReasoningModel(effectiveModel) {
			body.MaxCompletionTokens = req.MaxTokens
		} else {
			body.MaxTokens = req.MaxTokens
		}
	}

	return body
}

// Known context windows for Zen models.
// The /v1/models API does not return context_length, so we maintain
// this map as our source of truth. OpenAI model IDs shared with Zen
// are resolved by exact lookup in the OpenAI table through
// matchModelContextWindow.
var zenModelContextWindows = map[string]int{
	// DeepSeek V4
	"deepseek-v4-pro":        1000000,
	"deepseek-v4-flash":      1000000,
	"deepseek-v4-flash-free": 1000000,

	// Anthropic Claude
	"claude-fable-5":    200000,
	"claude-opus-4-8":   200000,
	"claude-opus-4-7":   200000,
	"claude-opus-4-6":   200000,
	"claude-opus-4-5":   200000,
	"claude-opus-4-1":   200000,
	"claude-sonnet-4-6": 200000,
	"claude-sonnet-4-5": 200000,
	"claude-sonnet-4":   200000,
	"claude-haiku-4-5":  200000,

	// Google Gemini
	"gemini-3.5-flash": 1048576,
	"gemini-3.1-pro":   2097152,
	"gemini-3-flash":   1048576,

	// Qwen
	"qwen3.7-max":  1000000,
	"qwen3.7-plus": 1000000,
	"qwen3.6-plus": 1000000,
	"qwen3.5-plus": 1000000,

	// GLM
	"glm-5.1": 128000,
	"glm-5":   128000,

	// MiniMax
	"minimax-m3":   1000000,
	"minimax-m2.7": 1000000,
	"minimax-m2.5": 1000000,

	// Kimi
	"kimi-k2.7-code": 128000,
	"kimi-k2.6":      128000,
	"kimi-k2.5":      128000,

	// Grok
	"grok-build-0.1": 1000000,

	// Big Pickle
	"big-pickle": 1000000,

	// MiMo
	"mimo-v2.5":     128000,
	"mimo-v2.5-pro": 1000000,

	// Free tier models
	"mimo-v2.5-free":        128000,
	"north-mini-code-free":  128000,
	"nemotron-3-ultra-free": 128000,
}

// Vision capability for Zen models. The /v1/models API returns no
// capability metadata, so this map is our source of truth, keyed by
// exact model ID — name-prefix rules must not be used here: mimo-v2.5
// accepts image input while mimo-v2.5-pro does not. Models absent
// from the map are not vision-capable.
var zenModelVision = map[string]bool{
	"mimo-v2.5":                    true,
	"mimo-v2.5-free":               true,
	"mimo-v2.5-pro":                false,
	"deepseek-v4-flash-vision-exp": true,
}

// Fetches model info from the appropriate /v1/models endpoint based on
// the model prefix (opencode-go/ → Go, opencode/ or bare → Zen).
func (o *opencodeZenProvider) fetchModelInfo(
	ctx context.Context, model string,
) (ModelInfo, error) {
	baseURL, effectiveModel := o.resolveModel(model)

	var resp struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
	}
	// Include session header for Zen API compliance.
	if err := o.client.withBaseURL(baseURL).getJSON(
		ctx, opencodeZenPlatform.modelsPath, &resp,
	); err != nil {
		return ModelInfo{}, err
	}

	for _, m := range resp.Data {
		if m.ID == effectiveModel {
			cw := m.ContextLength
			if cw == 0 {
				cw, _ = matchModelContextWindow(
					opencodeZenPlatform.name, effectiveModel,
				)
			}
			if cw == 0 {
				return ModelInfo{}, fmt.Errorf("model %q context length unknown", effectiveModel)
			}
			return ModelInfo{
				ContextWindow:  cw,
				SupportsTools:  true,
				SupportsVision: zenModelVision[effectiveModel],
			}, nil
		}
	}

	return ModelInfo{}, fmt.Errorf("model %q not found", effectiveModel)
}

// Returns model info via FetchModelInfo with provider config.
func (o *opencodeZenProvider) ModelInfo(
	ctx context.Context, model string,
) (ModelInfo, error) {
	if model == "" {
		model = o.model
	}

	info, err := FetchModelInfo(ctx, o, model, o.cfg)
	if zenTransportFor(o.cfg, model) == openAITransportChat &&
		openAIToolsModeFor(model) == openAIToolsResponsesOnly {

		info.SupportsTools = false
		info.ToolCalling = "Responses only; set opencode_zen.api or " +
			"models.<id>.api to auto or responses"
	}

	return info, err
}

// Streams a response over Chat Completions or Responses.
func (o *opencodeZenProvider) ChatStream(
	ctx context.Context, req ChatRequest,
) (<-chan StreamEvent, error) {
	model := req.Model
	if model == "" {
		model = o.model
	}

	if err := o.requireGoSession(model); err != nil {
		return nil, err
	}

	if err := o.checkToolTransport(model, req.Tools); err != nil {
		return nil, err
	}

	baseURL, effectiveModel := o.resolveModel(model)

	if zenTransportFor(o.cfg, model) == openAITransportResponses {

		return doResponsesChatStream(
			ctx, o.client.withBaseURL(baseURL), effectiveModel, req,
			modelReasoningEffort(o.cfg, model),
		)
	}

	body := zenChatRequestBody(effectiveModel, req, true)
	events, err := doChatCompletionsStream(
		ctx, o.client.withBaseURL(baseURL), effectiveModel, body,
	)
	if err != nil {

		return nil, fmt.Errorf("opencode_zen chat: %w", err)
	}

	return events, nil
}

// Fetches available models from the catalog the given model
// resolves to — the Go subscription endpoint for opencode-go/ models,
// the pay-as-you-go endpoint otherwise — so the list always contains
// the model named on the line above it. Go IDs retain their route prefix
// so selecting a row stays on the Go endpoint.
func (o *opencodeZenProvider) ListModels(
	ctx context.Context, model string,
) ([]ModelSummary, error) {
	if model == "" {
		model = o.model
	}

	goRoute := strings.HasPrefix(model, goModelPrefix)
	baseURL, _ := o.resolveModel(model)

	var resp struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
	}
	// Include session header for Zen API compliance.
	if err := o.client.withBaseURL(baseURL).getJSON(
		ctx, opencodeZenPlatform.modelsPath, &resp,
	); err != nil {
		return nil, err
	}

	models := make([]ModelSummary, len(resp.Data))
	for i, m := range resp.Data {
		cw := m.ContextLength
		if cw == 0 {
			// The API omits context_length; the registry is the
			// source of truth (same fallback as fetchModelInfo).
			cw, _ = matchModelContextWindow(
				opencodeZenPlatform.name, m.ID,
			)
		}
		id := m.ID
		if goRoute && !strings.HasPrefix(id, goModelPrefix) {
			id = goModelPrefix + id
		}
		models[i] = ModelSummary{
			ID:            id,
			ContextWindow: cw,
		}
	}

	return models, nil
}
