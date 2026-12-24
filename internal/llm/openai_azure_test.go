package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shmorby/internal/config"
)

// Checks Azure paths, deployment IDs, and explicit auth selection.
func TestOpenAIPlatformFor_AzurePreset(t *testing.T) {
	tests := []struct {
		name       string
		platform   string
		auth       string
		wantName   string
		wantHeader string
		wantValue  string
		wantPath   string
	}{
		{
			name:       "azure defaults to api-key",
			platform:   openAIPlatformAzure,
			wantName:   openAIPlatformAzure,
			wantHeader: "api-key",
			wantValue:  "secret",
			wantPath:   "/openai/v1/chat/completions",
		},
		{
			name:       "azure explicit bearer",
			platform:   openAIPlatformAzure,
			auth:       openAIAuthBearer,
			wantName:   openAIPlatformAzure,
			wantHeader: "Authorization",
			wantValue:  "Bearer secret",
			wantPath:   "/openai/v1/chat/completions",
		},
		{
			name:       "openai defaults to bearer",
			wantName:   openAIPlatformDefault,
			wantHeader: "Authorization",
			wantValue:  "Bearer secret",
			wantPath:   "/v1/chat/completions",
		},
		{
			name:       "openai ignores api-key",
			auth:       openAIAuthAPIKey,
			wantName:   openAIPlatformDefault,
			wantHeader: "Authorization",
			wantValue:  "Bearer secret",
			wantPath:   "/v1/chat/completions",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.OpenAI.Platform = tc.platform
			cfg.OpenAI.Auth = tc.auth
			platform := openAIPlatformFor(cfg)

			if platform.name != tc.wantName {
				t.Errorf("want platform %q, got %q",
					tc.wantName, platform.name)
			}
			path, err := platform.pathFor(openAITransportChat)
			if err != nil {
				t.Fatalf("pathFor: %v", err)
			}
			if path != tc.wantPath {
				t.Errorf("want path %q, got %q", tc.wantPath, path)
			}

			client := newOpenAIClient(
				platform, "https://example.test", "secret",
				0, nil,
			)
			headers := client.requestHeaders()
			if got := headers.Get(tc.wantHeader); got != tc.wantValue {
				t.Errorf("want %s %q, got %q",
					tc.wantHeader, tc.wantValue, got)
			}
		})
	}
}

// Checks Azure Responses path and deployment model ID preservation.
func TestOpenAIPlatformFor_AzureResponsesPath(t *testing.T) {
	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	platform := openAIPlatformFor(cfg)

	path, err := platform.pathFor(openAITransportResponses)
	if err != nil {
		t.Fatalf("pathFor: %v", err)
	}
	if path != "/openai/v1/responses" {
		t.Errorf("want /openai/v1/responses, got %q", path)
	}
	if got := platform.normalizeModel("my-deployment"); got != "my-deployment" {
		t.Errorf("want deployment ID preserved, got %q", got)
	}
	if platform.modelsPath != "/openai/v1/models" {
		t.Errorf("want /openai/v1/models, got %q", platform.modelsPath)
	}
}

// Checks Azure base URLs with or without the v1 suffix normalize to
// the resource root.
func TestNormalizeAzureBaseURL(t *testing.T) {
	tests := []string{
		"https://res.openai.azure.com",
		"https://res.openai.azure.com/",
		"https://res.openai.azure.com/openai",
		"https://res.openai.azure.com/openai/",
		"https://res.openai.azure.com/openai/v1",
		"https://res.openai.azure.com/openai/v1/",
		"https://res.openai.azure.com/v1",
	}
	for _, baseURL := range tests {
		t.Run(baseURL, func(t *testing.T) {
			want := "https://res.openai.azure.com"
			if got := normalizeAzureBaseURL(baseURL); got != want {
				t.Errorf("want %q, got %q", want, got)
			}
		})
	}
}

// Checks non-streaming Azure Chat Completions uses the v1 path,
// deployment ID, api-key header, and no api-version query.
func TestOpenAIChat_AzureChat_DeploymentAndAPIKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/openai/v1/chat/completions" {
				t.Errorf("want /openai/v1/chat/completions, got %s",
					r.URL.Path)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("want no api-version query, got %q",
					r.URL.RawQuery)
			}
			if got := r.Header.Get("api-key"); got != "azure-key" {
				t.Errorf("want api-key azure-key, got %q", got)
			}
			if got := r.Header.Get("Authorization"); got != "" {
				t.Errorf("want no Authorization header, got %q", got)
			}

			var body openaiRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			if body.Model != "prod-deployment" {
				t.Errorf("want deployment prod-deployment, got %q",
					body.Model)
			}
			if len(body.Messages) != 1 ||
				body.Messages[0].Role != "user" {
				t.Errorf("want user message, got %+v", body.Messages)
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, openaiResponseJSON(t,
				openaiMessage{
					Role:    "assistant",
					Content: strPtr("azure ok"),
				},
				"stop",
			))
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	cfg.OpenAI.Auth = openAIAuthAPIKey
	p := newOpenAIProvider(
		srv.URL+"/openai/v1/", "azure-key", "", "prod-deployment",
		120, cfg,
	)

	resp, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "azure ok" {
		t.Errorf("want azure ok, got %q", resp.Message.Content)
	}
}

// Checks explicit Bearer auth sends the Authorization header to Azure.
func TestOpenAIChat_AzureChat_BearerAuth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("Authorization"); got !=
				"Bearer entra-token" {
				t.Errorf("want bearer token, got %q", got)
			}
			if got := r.Header.Get("api-key"); got != "" {
				t.Errorf("want no api-key header, got %q", got)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, openaiResponseJSON(t,
				openaiMessage{
					Role:    "assistant",
					Content: strPtr("ok"),
				},
				"stop",
			))
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	cfg.OpenAI.Auth = openAIAuthBearer
	p := newOpenAIProvider(
		srv.URL, "entra-token", "", "deployment", 120, cfg,
	)

	if _, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
}

// Checks non-streaming Azure Responses uses the v1 path and maps the
// deployment ID and store flag.
func TestOpenAIResponses_AzureNonStreaming(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/openai/v1/responses" {
				t.Errorf("want /openai/v1/responses, got %s", r.URL.Path)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("want no api-version query, got %q",
					r.URL.RawQuery)
			}
			if got := r.Header.Get("api-key"); got != "azure-key" {
				t.Errorf("want api-key azure-key, got %q", got)
			}

			var body responsesRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			if body.Model != "prod-deployment" {
				t.Errorf("want deployment prod-deployment, got %q",
					body.Model)
			}
			if body.Store {
				t.Error("want store false")
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w,
				`{"id":"resp_az","status":"completed","output":[`+
					`{"type":"message","content":[{"type":"output_text",`+
					`"text":"azure responses ok"}]}],`+
					`"usage":{"input_tokens":2,"output_tokens":3,`+
					`"total_tokens":5}}`,
			)
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	cfg.OpenAI.API = openAIAPIResponses
	p := newOpenAIProvider(
		srv.URL, "azure-key", "", "prod-deployment", 120, cfg,
	)

	resp, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "azure responses ok" {
		t.Errorf("want azure responses ok, got %q",
			resp.Message.Content)
	}
	if resp.Usage.TotalTokens != 5 {
		t.Errorf("want 5 total tokens, got %d", resp.Usage.TotalTokens)
	}
}

// Checks streaming Azure Chat Completions reads SSE on the v1 path.
func TestOpenAIChatStream_AzureChat_SSE(t *testing.T) {
	const stream = "" +
		"data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}," +
		"\"finish_reason\":\"\"}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n" +
		"data: [DONE]\n\n"
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/openai/v1/chat/completions" {
				t.Errorf("want /openai/v1/chat/completions, got %s",
					r.URL.Path)
			}
			if got := r.Header.Get("api-key"); got != "azure-key" {
				t.Errorf("want api-key azure-key, got %q", got)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, stream)
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	p := newOpenAIProvider(
		srv.URL, "azure-key", "", "prod-deployment", 120, cfg,
	)

	ch, err := p.ChatStream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	var text string
	sawDone := false
	for event := range ch {
		switch event.Type {
		case "text":
			text += event.Delta
		case "done":
			sawDone = true
		case "error":
			t.Fatalf("stream error: %s", event.Delta)
		}
	}
	if text != "hello" {
		t.Errorf("want hello, got %q", text)
	}
	if !sawDone {
		t.Error("want done event")
	}
}

// Checks streaming Azure Responses reads SSE on the v1 path.
func TestOpenAIChatStream_AzureResponses_SSE(t *testing.T) {
	const stream = "" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\"," +
		"\"delta\":\"azure stream\"}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":" +
		"{\"status\":\"completed\",\"output\":[]}}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/openai/v1/responses" {
				t.Errorf("want /openai/v1/responses, got %s", r.URL.Path)
			}
			if got := r.Header.Get("api-key"); got != "azure-key" {
				t.Errorf("want api-key azure-key, got %q", got)
			}
			var body responsesRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			if !body.Stream || body.Store {
				t.Errorf("want stream and store=false, got %+v", body)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, stream)
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	cfg.OpenAI.API = openAIAPIResponses
	p := newOpenAIProvider(
		srv.URL, "azure-key", "", "prod-deployment", 120, cfg,
	)

	ch, err := p.ChatStream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	var text string
	for event := range ch {
		switch event.Type {
		case "text":
			text += event.Delta
		case "error":
			t.Fatalf("stream error: %s", event.Delta)
		}
	}
	if text != "azure stream" {
		t.Errorf("want azure stream, got %q", text)
	}
}

// Checks Azure HTTP errors name the platform and keep the body.
func TestOpenAIChat_AzureHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w,
				`{"error":{"message":"deployment not found"}}`)
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	p := newOpenAIProvider(
		srv.URL, "azure-key", "", "missing", 120, cfg,
	)

	_, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !strings.Contains(err.Error(), "azure returned status 400") {
		t.Errorf("want azure status error, got %v", err)
	}
	if !strings.Contains(err.Error(), "deployment not found") {
		t.Errorf("want provider message, got %v", err)
	}
}

// Checks Azure reasoning-effort 400s keep the tool guidance.
func TestOpenAIChat_AzureReasoningEffortError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w,
				`{"error":{"message":"Function tools with `+
					`reasoning_effort are not supported",`+
					`"param":"reasoning_effort"}}`)
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenAI.Platform = openAIPlatformAzure
	p := newOpenAIProvider(
		srv.URL, "azure-key", "", "gpt-6-luna", 120, cfg,
	)

	_, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []ToolDef{{Name: "shell"}},
	})
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !strings.Contains(err.Error(), "azure: model") {
		t.Errorf("want azure guidance, got %v", err)
	}
	if !strings.Contains(err.Error(), "openai.api: responses") {
		t.Errorf("want transport remedy, got %v", err)
	}
}

// Checks OpenAI platform and auth validation.
func TestValidateOpenAIConfig_PlatformAndAuth(t *testing.T) {
	tests := []struct {
		name     string
		platform string
		auth     string
		baseURL  string
		wantErr  string
	}{
		{name: "default openai", wantErr: ""},
		{name: "azure valid", platform: openAIPlatformAzure,
			baseURL: "https://res.openai.azure.com", wantErr: ""},
		{name: "azure bearer", platform: openAIPlatformAzure,
			auth:    openAIAuthBearer,
			baseURL: "https://res.openai.azure.com", wantErr: ""},
		{name: "unknown platform", platform: "aws",
			wantErr: "openai.platform"},
		{name: "unknown auth", auth: "oauth",
			wantErr: "openai.auth"},
		{name: "openai api_key rejected", auth: openAIAuthAPIKey,
			wantErr: "requires the azure platform"},
		{name: "azure missing base url",
			platform: openAIPlatformAzure,
			wantErr:  "openai.base_url"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.OpenAI.Platform = tc.platform
			cfg.OpenAI.Auth = tc.auth
			cfg.OpenAI.BaseURL = tc.baseURL

			err := validateOpenAIConfig(cfg)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("want no error, got %v", err)
				}

				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("want error containing %q, got %v",
					tc.wantErr, err)
			}
		})
	}
}
