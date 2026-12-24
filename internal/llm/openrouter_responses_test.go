package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shmorby/internal/config"
)

// Checks explicit config wins and auto preserves Chat Completions.
func TestOpenRouterTransportFor(t *testing.T) {
	cases := []struct {
		name     string
		api      string
		model    string
		override string
		want     openAITransport
	}{
		{name: "auto default", want: openAITransportChat},
		{name: "explicit chat", api: openAIAPIChat,
			want: openAITransportChat},
		{name: "explicit responses", api: openAIAPIResponses,
			want: openAITransportResponses},
		{
			name: "model override responses", api: openAIAPIChat,
			model: "openai/gpt-4o-mini", override: openAIAPIResponses,
			want: openAITransportResponses,
		},
		{
			name: "model override chat", api: openAIAPIResponses,
			model: "openai/gpt-4o-mini", override: openAIAPIChat,
			want: openAITransportChat,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.OpenRouter.API = tc.api
			if tc.model != "" {
				cfg.Models = map[string]config.ModelOverride{
					tc.model: {API: tc.override},
				}
			}

			if got := openRouterTransportFor(cfg, tc.model); got != tc.want {
				t.Errorf("want transport %q, got %q", tc.want, got)
			}
		})
	}
}

// Checks Responses request mapping, full model IDs, tools, images,
// usage, and stateless fields.
func TestOpenRouterResponsesChat_RequestShape(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			if r.Header.Get("Authorization") != "Bearer or-key" {
				t.Errorf(
					"want bearer auth, got %q",
					r.Header.Get("Authorization"),
				)
			}

			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read request body: %v", err)
			}

			var body responsesRequest
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			if body.Model != "openai/gpt-4o-mini" {
				t.Errorf(
					"want full model ID, got %q", body.Model,
				)
			}
			if body.Instructions != "be brief" {
				t.Errorf(
					"want instructions, got %q", body.Instructions,
				)
			}
			if body.Stream || body.Store {
				t.Errorf(
					"want stream=false store=false, got %+v", body,
				)
			}
			if len(body.Tools) != 1 || body.Tools[0].Name != "shell" {
				t.Errorf("want shell tool, got %+v", body.Tools)
			}
			if body.Reasoning == nil || body.Reasoning.Effort != "high" {
				t.Errorf("want high reasoning effort, got %+v",
					body.Reasoning)
			}
			content, err := json.Marshal(body.Input[0].Content)
			if err != nil {
				t.Fatalf("marshal input content: %v", err)
			}
			if !strings.Contains(string(content), "input_text") ||
				!strings.Contains(string(content), "input_image") ||
				!strings.Contains(string(content), "image/png;base64,") {
				t.Errorf("want text and image input, got %s", content)
			}

			var raw map[string]any
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatalf("decode raw request: %v", err)
			}
			if _, ok := raw["previous_response_id"]; ok {
				t.Error("want no previous_response_id")
			}
			if store, ok := raw["store"].(bool); !ok || store {
				t.Errorf("want raw store=false, got %v", raw["store"])
			}

			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"resp_or",` +
				`"status":"completed","output":[` +
				`{"type":"message","content":[{"type":"output_text",` +
				`"text":"checking"}]},` +
				`{"type":"function_call","call_id":"call-or",` +
				`"name":"shell","arguments":"{}"}],` +
				`"usage":{"input_tokens":9,"output_tokens":4,` +
				`"total_tokens":13}}`))
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenRouter.API = openAIAPIResponses
	cfg.Models = map[string]config.ModelOverride{
		"openai/gpt-4o-mini": {ReasoningEffort: "high"},
	}
	p := newOpenRouterProvider(
		srv.URL+"/api", "or-key", "", cfg,
	)

	resp, err := p.Chat(context.Background(), ChatRequest{
		Model:  "openai/gpt-4o-mini",
		System: "be brief",
		Messages: []Message{{
			Role:    "user",
			Content: "what is this?",
			Images: []ImageData{{
				MediaType: "image/png",
				Data:      []byte{1, 2, 3},
			}},
		}},
		Tools: []ToolDef{{Name: "shell"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	if gotPath != "/api/v1/responses" {
		t.Errorf("want /api/v1/responses, got %q", gotPath)
	}
	if resp.Message.Content != "checking" {
		t.Errorf("want text checking, got %q", resp.Message.Content)
	}
	if len(resp.ToolCalls) != 1 ||
		resp.ToolCalls[0].ID != "call-or" ||
		resp.ToolCalls[0].Name != "shell" {
		t.Errorf("want function call, got %+v", resp.ToolCalls)
	}
	if resp.FinishReason != "tool_calls" {
		t.Errorf("want finish reason tool_calls, got %q",
			resp.FinishReason)
	}
	if resp.Usage.TotalTokens != 13 {
		t.Errorf("want 13 total tokens, got %d",
			resp.Usage.TotalTokens)
	}
}

// Checks Responses SSE streaming and stateless request fields.
func TestOpenRouterResponsesChatStream_SSE(t *testing.T) {
	const stream = "" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\"," +
		"\"delta\":\"hello\"}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{" +
		"\"status\":\"completed\",\"usage\":{\"input_tokens\":4," +
		"\"output_tokens\":3,\"total_tokens\":7}}}\n\n"

	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Fatalf("read request body: %v", err)
			}

			var body responsesRequest
			if err := json.Unmarshal(data, &body); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			if body.Model != "openai/gpt-4o-mini:nitro" {
				t.Errorf("want full routed model ID, got %q",
					body.Model)
			}
			if !body.Stream || body.Store {
				t.Errorf(
					"want stream=true store=false, got %+v", body,
				)
			}

			var raw map[string]any
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Fatalf("decode raw request: %v", err)
			}
			if _, ok := raw["previous_response_id"]; ok {
				t.Error("want no previous_response_id")
			}

			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(stream))
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenRouter.API = openAIAPIResponses
	p := newOpenRouterProvider(
		srv.URL+"/api", "or-key", "", cfg,
	)

	ch, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "openai/gpt-4o-mini:nitro",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	var got []StreamEvent
	for event := range ch {
		got = append(got, event)
	}
	counts := map[string]int{}
	for _, event := range got {
		counts[event.Type]++
	}
	for _, kind := range []string{"text", "usage", "done"} {
		if counts[kind] != 1 {
			t.Errorf(
				"want one %s event, got %d: %+v",
				kind, counts[kind], got,
			)
		}
	}

	if gotPath != "/api/v1/responses" {
		t.Errorf("want /api/v1/responses, got %q", gotPath)
	}
}

// Checks Chat Completions streaming emits text events.
func TestOpenRouterChatStream_ChatTransportSSE(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			if r.Header.Get("Authorization") != "Bearer or-key" {
				t.Errorf(
					"want bearer auth, got %q",
					r.Header.Get("Authorization"),
				)
			}

			var body openaiRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode request: %v", err)
			}
			if body.Model != "openai/gpt-4o-mini" {
				t.Errorf("want full model ID, got %q", body.Model)
			}
			if !body.Stream {
				t.Error("want stream true")
			}
			if body.StreamOptions == nil ||
				!body.StreamOptions.IncludeUsage {

				t.Error("want stream_options.include_usage true")
			}

			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":"+
				"{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n")
			_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		},
	))
	defer srv.Close()

	p := newOpenRouterProvider(
		srv.URL+"/api", "or-key", "", config.Config{},
	)

	ch, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "openai/gpt-4o-mini",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	var got []string
	for event := range ch {
		if event.Type == "text" {
			got = append(got, event.Delta)
		}
	}
	if len(got) != 1 || got[0] != "hello" {
		t.Errorf("want ['hello'], got %v", got)
	}
	if gotPath != "/api/v1/chat/completions" {
		t.Errorf("want /api/v1/chat/completions, got %q", gotPath)
	}
}

// Checks invalid OpenRouter transport and effort values are rejected.
func TestNewProvider_OpenRouter_RejectsInvalidConfig(t *testing.T) {
	cases := []struct {
		name     string
		api      string
		model    string
		effort   string
		modelAPI string
		want     string
	}{
		{
			name: "invalid api", api: "completion",
			want: "openrouter.api",
		},
		{
			name: "invalid model effort", api: openAIAPIAuto,
			model: "openai/gpt-4o-mini", effort: "extreme",
			want: "models.openai/gpt-4o-mini.reasoning_effort",
		},
		{
			name: "invalid model api", api: openAIAPIAuto,
			model: "openai/gpt-4o-mini", modelAPI: "completion",
			want: "models.openai/gpt-4o-mini.api",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.Provider = "openrouter"
			cfg.OpenRouter.APIKey = "or-key"
			cfg.OpenRouter.API = tc.api
			if tc.model != "" {
				cfg.Models = map[string]config.ModelOverride{
					tc.model: {
						ReasoningEffort: tc.effort,
						API:             tc.modelAPI,
					},
				}
			}

			_, err := NewProvider(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("want error containing %q, got %v",
					tc.want, err)
			}
		})
	}
}

// Checks Responses HTTP failures carry the provider prefix and body.
func TestOpenRouterResponsesChat_HTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(
				`{"error":{"code":"invalid_prompt",` +
					`"message":"bad request"}}`,
			))
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpenRouter.API = openAIAPIResponses
	p := newOpenRouterProvider(
		srv.URL+"/api", "or-key", "", cfg,
	)

	_, err := p.Chat(context.Background(), ChatRequest{
		Model:    "openai/gpt-4o-mini",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("expected HTTP error, got nil")
	}
	if !strings.Contains(err.Error(), "openrouter responses") ||
		!strings.Contains(err.Error(), "bad request") {
		t.Errorf("want provider error with body, got %v", err)
	}
}
