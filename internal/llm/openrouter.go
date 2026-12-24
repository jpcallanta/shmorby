package llm

import (
	"context"
	"fmt"
	"time"

	"shmorby/internal/config"
)

// openRouterProvider sends requests to the OpenRouter API.
type openRouterProvider struct {
	model  string
	client *openAIClient
	cfg    config.Config
}

// Validates the openrouter transport setting.
func validateOpenRouterConfig(cfg config.Config) error {
	if err := validateAPIValue(
		"openrouter.api", cfg.OpenRouter.API,
	); err != nil {

		return err
	}

	if err := validateModelAPIs(cfg); err != nil {

		return err
	}

	return validateModelReasoningEfforts(cfg)
}

// OpenRouter text models serve both transports, so auto keeps the
// existing Chat Completions default; responses must be explicit.
func openRouterTransportFor(
	cfg config.Config, model string,
) openAITransport {
	api := cfg.OpenRouter.API
	if override := modelAPI(cfg, model); override != "" {
		api = override
	}

	return resolveOpenAITransport(api, false)
}

// Returns a new OpenRouter provider with a 120s HTTP client timeout.
func newOpenRouterProvider(
	baseURL, apiKey, model string,
	cfg config.Config,
) *openRouterProvider {
	return &openRouterProvider{
		model: model,
		client: newOpenAIClient(
			openRouterPlatform, baseURL, apiKey, 120*time.Second, nil,
		),
		cfg: cfg,
	}
}

// Returns the provider name "openrouter".
func (o *openRouterProvider) Name() string {
	return "openrouter"
}

// Sends a chat request to OpenRouter and returns the parsed response.
func (o *openRouterProvider) Chat(
	ctx context.Context, req ChatRequest,
) (ChatResponse, error) {
	model := req.Model
	if model == "" {
		model = o.model
	}

	if openRouterTransportFor(o.cfg, model) == openAITransportResponses {
		return doResponsesChat(
			ctx, o.client, model, req,
			modelReasoningEffort(o.cfg, model),
		)
	}

	body := openRouterChatRequestBody(model, req, false)
	cr, err := doChatCompletions(ctx, o.client, model, body)
	if err != nil {

		return ChatResponse{}, fmt.Errorf("openrouter chat: %w", err)
	}

	return cr, nil
}

// Builds a Chat Completions request for OpenRouter.
func openRouterChatRequestBody(
	model string, req ChatRequest, stream bool,
) openaiRequest {
	body := openaiRequest{
		Model:    model,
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
		if IsReasoningModel(model) {
			body.MaxCompletionTokens = req.MaxTokens
		} else {
			body.MaxTokens = req.MaxTokens
		}
	}

	return body
}

// Fetches model info from the OpenRouter /api/v1/models endpoint.
func (o *openRouterProvider) fetchModelInfo(
	ctx context.Context, model string,
) (ModelInfo, error) {
	var resp struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
	}
	if err := o.client.getJSON(
		ctx, openRouterPlatform.modelsPath, &resp,
	); err != nil {
		return ModelInfo{}, err
	}

	for _, m := range resp.Data {
		if m.ID == model {
			cw := m.ContextLength
			if cw == 0 {
				cw = 8192
			}
			return ModelInfo{
				ContextWindow: cw,
				SupportsTools: true,
			}, nil
		}
	}

	return ModelInfo{}, fmt.Errorf("model %q not found", model)
}

// Returns model info via FetchModelInfo with provider config.
func (o *openRouterProvider) ModelInfo(
	ctx context.Context, model string,
) (ModelInfo, error) {
	if model == "" {
		model = o.model
	}
	return FetchModelInfo(ctx, o, model, o.cfg)
}

// Streams a response over Chat Completions or Responses.
func (o *openRouterProvider) ChatStream(
	ctx context.Context, req ChatRequest,
) (<-chan StreamEvent, error) {
	model := req.Model
	if model == "" {
		model = o.model
	}

	if openRouterTransportFor(o.cfg, model) == openAITransportResponses {

		return doResponsesChatStream(
			ctx, o.client, model, req,
			modelReasoningEffort(o.cfg, model),
		)
	}

	body := openRouterChatRequestBody(model, req, true)
	events, err := doChatCompletionsStream(ctx, o.client, model, body)
	if err != nil {

		return nil, fmt.Errorf("openrouter chat: %w", err)
	}

	return events, nil
}

// Fetches available models from the OpenRouter /v1/models endpoint,
// including context_length when the platform supplies it.
func (o *openRouterProvider) ListModels(
	ctx context.Context, _ string,
) ([]ModelSummary, error) {
	var resp struct {
		Data []struct {
			ID            string `json:"id"`
			ContextLength int    `json:"context_length"`
		} `json:"data"`
	}
	if err := o.client.getJSON(
		ctx, openRouterPlatform.modelsPath, &resp,
	); err != nil {
		return nil, err
	}

	models := make([]ModelSummary, len(resp.Data))
	for i, m := range resp.Data {
		models[i] = ModelSummary{
			ID:            m.ID,
			ContextWindow: m.ContextLength,
		}
	}

	return models, nil
}
