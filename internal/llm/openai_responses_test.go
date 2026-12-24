package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"shmorby/internal/config"
)

// Checks capability lookup for snapshots and boundary cases.
func TestOpenAIToolsModeFor_SnapshotIDs(t *testing.T) {
	cases := []struct {
		model string
		want  openAIToolsMode
	}{
		{"gpt-5.4-mini", openAIToolsEffortNone},
		{"gpt-5.5-2026-10-01", openAIToolsEffortNone},
		{"gpt-5.6-terra-2026-10-01", openAIToolsEffortNone},
		{"gpt-6-luna-2026-09-01", openAIToolsEffortNone},
		{"gpt-6-sol", openAIToolsEffortNone},
		{"gpt-6-astra", openAIToolsResponsesOnly},
		{"gpt-6.1-sol", openAIToolsResponsesOnly},
		{"gpt-6.1-terra", openAIToolsResponsesOnly},
		{"gpt-6.2-astra", openAIToolsResponsesOnly},
		{"gpt-6.2-sol-2026-11-01", openAIToolsResponsesOnly},
		{"gpt-6-cyber", openAIToolsResponsesOnly},
		{"gpt-6-new-alias", openAIToolsResponsesOnly},
		{"openai/gpt-6-luna-2026-09-01", openAIToolsEffortNone},
		{"gpt-6xyz", openAIToolsDefault},
		{"gpt-4o", openAIToolsDefault},
	}
	for _, tc := range cases {
		t.Run(tc.model, func(t *testing.T) {
			if got := openAIToolsModeFor(tc.model); got != tc.want {
				t.Errorf("want mode %d, got %d", tc.want, got)
			}
		})
	}
}

// Checks supported tool models set reasoning effort to none.
func TestOpenAIChat_ToolsWithEffortNone_SetsReasoningEffort(t *testing.T) {
	models := []string{"gpt-6-luna", "gpt-5.5", "gpt-5.6-terra"}
	for _, model := range models {
		t.Run(model, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					var body openaiRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode request: %v", err)
					}
					if body.ReasoningEffort != "none" {
						t.Errorf(
							"want reasoning_effort none, got %q",
							body.ReasoningEffort,
						)
					}
					w.Header().Set("Content-Type", "application/json")
					response := `{"choices":[{"message":{"role":` +
						`"assistant","content":"ok"},"finish_reason":` +
						`"stop"}]}`
					_, _ = w.Write([]byte(response))
				},
			))
			defer srv.Close()
			p := newOpenAIProvider(
				srv.URL, "key", "", model, 120, config.Config{},
			)
			_, err := p.Chat(context.Background(), ChatRequest{
				Tools: []ToolDef{{Name: "shell"}},
			})
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}
		})
	}
}

// Checks requests without tools omit automatic reasoning effort.
func TestOpenAIChat_NoTools_OmitsReasoningEffort(t *testing.T) {
	body := (&openaiProvider{
		model: "gpt-6-luna",
	}).chatRequestBody(ChatRequest{Model: "gpt-6-luna"}, false)
	if body.ReasoningEffort != "" {
		t.Errorf("want omitted reasoning_effort, got %q", body.ReasoningEffort)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	if strings.Contains(string(encoded), "reasoning_effort") {
		t.Errorf("want reasoning_effort omitted, got %s", encoded)
	}
}

// Checks model and global reasoning-effort overrides take precedence.
func TestOpenAIChat_ReasoningEffortOverride_Wins(t *testing.T) {
	cfg := config.Config{}
	cfg.OpenAI.ReasoningEffort = "medium"
	cfg.Models = map[string]config.ModelOverride{
		"gpt-6-luna": {ReasoningEffort: "high"},
	}
	body := (&openaiProvider{cfg: cfg}).chatRequestBody(
		ChatRequest{Model: "gpt-6-luna", Tools: []ToolDef{{Name: "shell"}}},
		false,
	)
	if body.ReasoningEffort != "high" {
		t.Errorf("want model override high, got %q", body.ReasoningEffort)
	}

	cfg.Models = nil
	if got := openAIReasoningEffort(cfg, "gpt-6-luna"); got != "medium" {
		t.Errorf("want global override medium, got %q", got)
	}
}

// Checks Responses-only models fail before a forced Chat request.
func TestOpenAIChat_ResponsesOnlyModel_ReturnsActionableError(t *testing.T) {
	models := []string{
		"gpt-6-astra", "gpt-6.1-sol", "gpt-6.1-terra",
		"gpt-6.2-astra", "gpt-6.2-sol",
	}
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.WriteHeader(http.StatusNoContent)
		},
	))
	defer srv.Close()
	cfg := config.Config{}
	cfg.OpenAI.API = openAIAPIChat
	p := newOpenAIProvider(srv.URL, "key", "", "", 120, cfg)

	for _, model := range models {
		t.Run(model, func(t *testing.T) {
			_, err := p.Chat(context.Background(), ChatRequest{
				Model: model, Tools: []ToolDef{{Name: "shell"}},
			})
			var capabilityErr *OpenAIToolCapabilityError
			if !errors.As(err, &capabilityErr) {
				t.Fatalf("want typed capability error, got %v", err)
			}
			if !strings.Contains(err.Error(), "openai.api") {
				t.Errorf("want actionable error, got %v", err)
			}
		})
	}
	if requests != 0 {
		t.Errorf("want 0 HTTP requests, got %d", requests)
	}
}

// Checks unsupported reasoning-effort errors include guidance and details.
func TestOpenAIChat_ReasoningEffort400_MapsToGuidance(t *testing.T) {
	const apiError = `{"error":{"message":` +
		`"Function tools with reasoning_effort are not supported",` +
		`"param":"reasoning_effort"}}`
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			calls++
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(apiError))
		},
	))
	defer srv.Close()
	p := newOpenAIProvider(
		srv.URL, "key", "", "gpt-6-luna", 120, config.Config{},
	)
	_, err := p.Chat(context.Background(), ChatRequest{
		Tools: []ToolDef{{Name: "shell"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "openai.api: responses") ||
		!strings.Contains(err.Error(), apiError) {
		t.Errorf("want guidance and raw API body, got %v", err)
	}
	if calls != 1 {
		t.Errorf("want one request with no retry, got %d", calls)
	}
}

// Checks message, tool, and image mappings for Responses requests.
func TestOpenAIResponsesRequest_MapsMessagesToolsAndImages(t *testing.T) {
	body := buildResponsesRequest(ChatRequest{
		Model:     "gpt-6-astra",
		System:    "system instructions",
		MaxTokens: 4096,
		Messages: []Message{
			{Role: "user", Content: "inspect image", Images: []ImageData{{
				MediaType: "image/png", Data: []byte("image-data"),
			}}},
			{Role: "assistant", Content: "calling tool", ToolCalls: []ToolCall{{
				ID: "call-1", Name: "shell", Args: `{"cmd":"pwd"}`,
			}}},
			{Role: "tool", ToolCallID: "call-1", Content: "/tmp"},
		},
		Tools: []ToolDef{{
			Name: "shell", Description: "run command",
			Parameters: map[string]any{"type": "object"},
		}},
	}, true, "high")
	if body.Store {
		t.Error("want store false")
	}
	if body.Model != "gpt-6-astra" || body.Instructions != "system instructions" {
		t.Errorf("incorrect model or instructions: %+v", body)
	}
	if !body.Stream || body.MaxOutputTokens != 4096 ||
		body.Reasoning == nil || body.Reasoning.Effort != "high" {
		t.Errorf("incorrect stream settings: %+v", body)
	}
	if len(body.Input) != 4 {
		t.Fatalf("want 4 input items, got %d", len(body.Input))
	}
	if len(body.Tools) != 1 || body.Tools[0].Name != "shell" ||
		body.Tools[0].Description != "run command" {
		t.Errorf("want flat Responses tool definition, got %+v", body.Tools)
	}
	encodedTool, err := json.Marshal(body.Tools[0])
	if err != nil {
		t.Fatalf("marshal tool: %v", err)
	}
	if !strings.Contains(string(encodedTool), `"strict":false`) {
		t.Errorf(
			"want explicit strict false, got %s", encodedTool,
		)
	}
	if body.Input[2].Type != "function_call" ||
		body.Input[2].CallID != "call-1" || body.Input[2].Name != "shell" {
		t.Errorf("want function_call input, got %+v", body.Input[2])
	}
	if body.Input[3].Type != "function_call_output" ||
		body.Input[3].CallID != "call-1" || body.Input[3].Output != "/tmp" {
		t.Errorf("want function_call_output input, got %+v", body.Input[3])
	}
	content, err := json.Marshal(body.Input[0].Content)
	if err != nil {
		t.Fatalf("marshal input content: %v", err)
	}
	if !strings.Contains(string(content), "input_text") ||
		!strings.Contains(string(content), "input_image") ||
		!strings.Contains(string(content), "image/png;base64,") {
		t.Errorf("want text and data-URI image content, got %s", content)
	}
}

// Checks function-call, text, ID, and usage response mapping.
func TestOpenAIResponsesParse_FunctionCall(t *testing.T) {
	resp, err := parseResponsesResponse(responsesAPIResponse{
		ID:     "resp_1",
		Status: "completed",
		Output: []responsesOutputItem{
			{Type: "message", Content: []responsesOutputContent{{
				Type: "output_text", Text: "checking",
			}}},
			{Type: "function_call", CallID: "call-1", Name: "shell", Arguments: `{}`},
		},
		Usage: &responsesUsage{InputTokens: 10, OutputTokens: 5, TotalTokens: 15},
	}, "openai")
	if err != nil {
		t.Fatalf("parseResponsesResponse: %v", err)
	}
	if resp.ID != "resp_1" || resp.Message.Content != "checking" {
		t.Errorf("want response id and text, got %+v", resp)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "call-1" ||
		resp.ToolCalls[0].Args != `{}` {
		t.Errorf("want function call, got %+v", resp.ToolCalls)
	}
	if resp.FinishReason != "tool_calls" || resp.Usage.TotalTokens != 15 {
		t.Errorf("want tool finish and usage, got %+v", resp)
	}
}

// Checks incomplete and failed Responses results.
func TestOpenAIResponsesParse_IncompleteAndFailed(t *testing.T) {
	incomplete, err := parseResponsesResponse(responsesAPIResponse{
		Status: "incomplete",
		IncompleteDetails: &responsesIncomplete{
			Reason: "max_output_tokens",
		},
	}, "openai")
	if err != nil {
		t.Fatalf("parse incomplete response: %v", err)
	}
	if incomplete.FinishReason != "length" {
		t.Errorf("want finish reason length, got %q", incomplete.FinishReason)
	}
	_, err = parseResponsesResponse(responsesAPIResponse{
		Status: "incomplete",
		IncompleteDetails: &responsesIncomplete{
			Reason: "content_filter",
		},
	}, "openai")
	if err == nil || !strings.Contains(err.Error(), "content_filter") {
		t.Errorf("want content-filter incomplete error, got %v", err)
	}
	_, err = parseResponsesResponse(responsesAPIResponse{
		Status: "completed",
		Output: []responsesOutputItem{{
			Type: "function_call", Name: "shell", Arguments: "not-json",
		}},
	}, "openai")
	if err == nil {
		t.Error("want invalid function-call arguments to fail")
	}
	_, err = parseResponsesResponse(responsesAPIResponse{
		Status: "failed", Error: &responsesAPIError{Message: "failed"},
	}, "openai")
	if err == nil || !strings.Contains(err.Error(), "failed") {
		t.Errorf("want failure message, got %v", err)
	}
}

// Checks automatic Responses routing, privacy, and usage mapping.
func TestOpenAIResponsesChat_StoreFalseAndUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/responses" {
				t.Errorf("want /v1/responses, got %s", r.URL.Path)
			}
			var body responsesRequest
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode request: %v", err)
			}
			if body.Store {
				t.Error("want store false")
			}
			w.Header().Set("Content-Type", "application/json")
			response := `{"id":"resp_2","status":"completed",` +
				`"output":[{"type":"message","content":[{` +
				`"type":"output_text","text":"ok"}]}],` +
				`"usage":{"input_tokens":2,"output_tokens":3,` +
				`"total_tokens":5}}`
			_, _ = fmt.Fprint(w, response)
		},
	))
	defer srv.Close()
	cfg := config.Config{}
	p := newOpenAIProvider(srv.URL, "key", "", "gpt-6-astra", 120, cfg)
	resp, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []ToolDef{{Name: "shell"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "ok" || resp.Usage.TotalTokens != 5 {
		t.Errorf("want text and usage, got %+v", resp)
	}
}

// Checks text, reasoning, tool-call, usage, and completion events.
func TestOpenAIResponsesStream_Events(t *testing.T) {
	const stream = "" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n" +
		"event: response.reasoning_summary_text.delta\n" +
		"data: {\"type\":\"response.reasoning_summary_text.delta\"" +
		",\"delta\":\"thinking\"}\n\n" +
		"event: response.output_item.added\n" +
		"data: {\"type\":\"response.output_item.added\",\"item\":" +
		"{\"id\":\"item-1\",\"type\":\"function_call\"," +
		"\"call_id\":\"call-1\",\"name\":\"shell\"," +
		"\"arguments\":\"\"}}\n\n" +
		"event: response.function_call_arguments.done\n" +
		"data: {\"type\":\"response.function_call_arguments.done\"," +
		"\"item_id\":\"item-1\",\"arguments\":\"{}\"}\n\n" +
		"event: response.output_item.done\n" +
		"data: {\"type\":\"response.output_item.done\",\"item\":" +
		"{\"id\":\"item-1\",\"type\":\"function_call\"," +
		"\"call_id\":\"call-1\",\"name\":\"shell\"," +
		"\"arguments\":\"{}\"}}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":" +
		"{\"status\":\"completed\",\"output\":[{" +
		"\"id\":\"item-1\",\"type\":\"function_call\"," +
		"\"call_id\":\"call-1\",\"name\":\"shell\"," +
		"\"arguments\":\"{}\"}],\"usage\":" +
		"{\"input_tokens\":4,\"output_tokens\":3," +
		"\"total_tokens\":7}}}\n\n"
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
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
	cfg.OpenAI.API = openAIAPIResponses
	p := newOpenAIProvider(srv.URL, "key", "", "gpt-4o", 120, cfg)
	ch, err := p.ChatStream(context.Background(), ChatRequest{
		Tools: []ToolDef{{Name: "shell"}},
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
		if event.Type == "tool-call" &&
			(event.ToolID != "call-1" || event.Content != `{}`) {
			t.Errorf("unexpected tool event: %+v", event)
		}
	}
	for _, kind := range []string{
		"text", "reasoning", "tool-call", "usage", "done",
	} {
		if counts[kind] != 1 {
			t.Errorf("want one %s event, got %d: %+v", kind, counts[kind], got)
		}
	}
}

// Checks failed response events surface their API message.
func TestOpenAIResponsesStream_Failed(t *testing.T) {
	ctx := context.Background()
	ch := make(chan StreamEvent, 1)
	keepGoing := handleResponsesStreamEvent(
		ctx, ch, "openai", "response.failed",
		[]byte(`{"type":"response.failed","response":{"error":`+
			`{"message":"provider failed"}}}`),
		map[string]responsesOutputItem{}, map[string]bool{},
	)
	if keepGoing {
		t.Fatal("failed response should stop the stream")
	}
	if event := <-ch; event.Type != "error" ||
		!strings.Contains(event.Delta, "provider failed") {
		t.Errorf("want provider error event, got %+v", event)
	}
}

// Checks top-level API error events preserve their message.
func TestOpenAIResponsesStream_ErrorMessage(t *testing.T) {
	ch := make(chan StreamEvent, 1)
	keepGoing := handleResponsesStreamEvent(
		context.Background(), ch, "openai", "error",
		[]byte(`{"type":"error","message":"rate limit exceeded"}`),
		map[string]responsesOutputItem{}, map[string]bool{},
	)
	if keepGoing {
		t.Fatal("error event should stop the stream")
	}
	if event := <-ch; event.Type != "error" ||
		!strings.Contains(event.Delta, "rate limit exceeded") {
		t.Errorf("want API error message, got %+v", event)
	}
}

// Checks incomplete streams only finish for output-token limits.
func TestOpenAIResponsesStream_Incomplete(t *testing.T) {
	cases := []struct {
		name       string
		reason     string
		wantType   string
		wantReason string
	}{
		{
			name:   "max output tokens",
			reason: "max_output_tokens", wantType: "done",
		},
		{
			name:   "content filter",
			reason: "content_filter", wantType: "error",
			wantReason: "content_filter",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ch := make(chan StreamEvent, 2)
			response, err := json.Marshal(responsesAPIResponse{
				Status: "incomplete",
				IncompleteDetails: &responsesIncomplete{
					Reason: tc.reason,
				},
			})
			if err != nil {
				t.Fatalf("marshal response: %v", err)
			}
			data, err := json.Marshal(map[string]any{
				"type":     "response.incomplete",
				"response": json.RawMessage(response),
			})
			if err != nil {
				t.Fatalf("marshal event: %v", err)
			}
			keepGoing := handleResponsesStreamEvent(
				context.Background(), ch, "openai", "response.incomplete", data,
				map[string]responsesOutputItem{}, map[string]bool{},
			)
			if got := <-ch; got.Type != tc.wantType ||
				!strings.Contains(got.Delta, tc.wantReason) {
				t.Errorf("want %s event, got %+v", tc.wantType, got)
			}
			if keepGoing {
				t.Error("terminal incomplete event should stop the stream")
			}
		})
	}
}

// Checks model-family matching respects name boundaries.
func TestOpenAIToolsModeFor_PrefixBoundaries(t *testing.T) {
	if got := openAIToolsModeFor("gpt-6xyz"); got != openAIToolsDefault {
		t.Errorf("gpt-6xyz: want default mode, got %d", got)
	}
	mode := openAIToolsModeFor("gpt-6-luna-snapshot")
	if mode != openAIToolsEffortNone {
		t.Errorf("snapshot: want effort-none mode, got %d", mode)
	}
}

// Checks GPT-6 context, output, reasoning, and vision capabilities.
func TestOpenAIModelRegistries_GPT6(t *testing.T) {
	models := []string{
		"gpt-6-sol", "gpt-6-luna", "gpt-6-astra",
		"gpt-6.1-sol", "gpt-6.1-terra", "gpt-6.2-astra",
		"gpt-6.2-sol", "gpt-6-cyber", "gpt-6-future",
	}
	for _, model := range models {
		t.Run(model, func(t *testing.T) {
			if got, ok := matchOpenAIContextWindow(model); !ok || got != 1050000 {
				t.Errorf("context window: want 1050000, got %d (%t)", got, ok)
			}
			if got, ok := matchOpenAIMaxOutputTokens(model); !ok || got != 128000 {
				t.Errorf("max output: want 128000, got %d (%t)", got, ok)
			}
			if !IsReasoningModel(model) {
				t.Errorf("want %q to be a reasoning model", model)
			}
			if !supportsVisionHeuristic(model) {
				t.Errorf("want %q to support vision", model)
			}
		})
	}
}

// Checks automatic routing selects Responses when required.
func TestOpenAITransportFor_AutoRoutesResponsesOnlyModels(t *testing.T) {
	cfg := config.Config{}
	for _, model := range []string{"gpt-6-astra", "gpt-6.1-sol", "gpt-6.2-sol"} {
		if got := openAITransportFor(cfg, model); got != openAIAPIResponses {
			t.Errorf("%s: want responses transport, got %q", model, got)
		}
	}
	if got := openAITransportFor(cfg, "gpt-6-luna"); got != openAIAPIChat {
		t.Errorf("gpt-6-luna: want chat transport, got %q", got)
	}

	cfg.Models = map[string]config.ModelOverride{
		"gpt-6-luna":  {API: openAIAPIResponses},
		"gpt-6-astra": {API: openAIAPIChat},
	}
	if got := openAITransportFor(cfg, "gpt-6-luna"); got != openAIAPIResponses {
		t.Errorf("gpt-6-luna override: want responses, got %q", got)
	}
	if got := openAITransportFor(cfg, "gpt-6-astra"); got != openAIAPIChat {
		t.Errorf("gpt-6-astra override: want chat, got %q", got)
	}
}

// Checks invalid OpenAI API transport configuration is rejected.
func TestNewProvider_OpenAI_RejectsInvalidAPIConfig(t *testing.T) {
	cfg := config.Config{}
	cfg.Provider = "openai"
	cfg.OpenAI.API = "completion"
	if _, err := NewProvider(cfg); err == nil ||
		!strings.Contains(err.Error(), "openai.api") {
		t.Errorf("want invalid API configuration error, got %v", err)
	}
}

// Checks unsupported per-model reasoning effort is rejected.
func TestNewProvider_OpenAI_RejectsInvalidReasoningEffort(t *testing.T) {
	cfg := config.Config{}
	cfg.Provider = "openai"
	cfg.OpenAI.APIKey = "test-key"
	cfg.Models = map[string]config.ModelOverride{
		"gpt-6-luna": {ReasoningEffort: "extreme"},
	}
	if _, err := NewProvider(cfg); err == nil ||
		!strings.Contains(err.Error(), "models.gpt-6-luna.reasoning_effort") {
		t.Errorf("want invalid reasoning effort error, got %v", err)
	}
}

// Checks transport-specific metadata is excluded from the shared cache.
func TestFetchModelInfo_OpenAITransportMetadataIsNotCached(t *testing.T) {
	resetModelInfoCache()
	t.Cleanup(resetModelInfoCache)

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, `{"data":{}}`)
		},
	))
	defer srv.Close()
	cfg := config.Config{}
	cfg.OpenAI.API = openAIAPIChat
	p := newOpenAIProvider(srv.URL, "key", "", "gpt-6-astra", 120, cfg)

	info, err := FetchModelInfo(
		context.Background(), p, "gpt-6-astra", cfg,
	)
	if err != nil {
		t.Fatalf("FetchModelInfo: %v", err)
	}
	if info.SupportsTools || info.ToolCalling == "" {
		t.Errorf("want transport-specific metadata, got %+v", info)
	}

	cached, err := FetchModelInfo(
		context.Background(), &mockFetcher{err: fmt.Errorf("unused")},
		"gpt-6-astra", config.Config{},
	)
	if err != nil {
		t.Fatalf("cached FetchModelInfo: %v", err)
	}
	if !cached.SupportsTools || cached.ToolCalling != "" {
		t.Errorf("want provider-neutral cached metadata, got %+v", cached)
	}

	info, err = p.ModelInfo(context.Background(), "gpt-6-astra")
	if err != nil {
		t.Fatalf("OpenAI ModelInfo: %v", err)
	}
	if info.SupportsTools || info.ToolCalling == "" {
		t.Errorf("want OpenAI transport metadata restored, got %+v", info)
	}
}

// Checks GPT-6 model metadata survives model-info API failures.
func TestOpenAIModelInfo_GPT6RegistryOnAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		},
	))
	defer srv.Close()
	cfg := config.Config{}
	cfg.OpenAI.API = openAIAPIChat
	p := newOpenAIProvider(srv.URL, "key", "", "gpt-6-astra", 120, cfg)
	info, err := p.ModelInfo(context.Background(), "gpt-6-astra")
	if err != nil {
		t.Fatalf("ModelInfo: %v", err)
	}
	if info.ContextWindow != 1050000 || info.MaxOutputTokens != 128000 {
		t.Errorf("want GPT-6 registry values, got %+v", info)
	}
	if info.SupportsTools ||
		!strings.Contains(info.ToolCalling, "Responses only") {
		t.Errorf("want chat transport capability warning, got %+v", info)
	}
}

func TestReasoningOptions_OpenAIReasoningModel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"

	options := ReasoningOptions(cfg, "gpt-6-luna")
	for _, want := range []string{"none", "minimal", "medium", "max"} {
		if !containsEffort(options, want) {
			t.Errorf("want %q in options, got %v", want, options)
		}
	}
}

func TestReasoningOptions_OmitNoneForResponsesOnly(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"

	options := ReasoningOptions(cfg, "gpt-6-astra")
	if containsEffort(options, "none") {
		t.Errorf("none should be omitted, got %v", options)
	}
}

func TestReasoningOptions_ResponsesProviders(t *testing.T) {
	for _, tc := range []struct {
		name     string
		provider string
		setAPI   func(*config.Config, string)
	}{
		{
			name:     "openrouter",
			provider: "openrouter",
			setAPI: func(cfg *config.Config, api string) {
				cfg.OpenRouter.API = api
			},
		},
		{
			name:     "opencode zen",
			provider: "opencode_zen",
			setAPI: func(cfg *config.Config, api string) {
				cfg.OpencodeZen.API = api
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Provider = tc.provider
			tc.setAPI(&cfg, "chat")
			if got := ReasoningOptions(
				cfg, "openai/gpt-6-luna",
			); len(got) != 0 {
				t.Errorf("chat transport should hide options: %v", got)
			}
			tc.setAPI(&cfg, "responses")
			if got := ReasoningOptions(
				cfg, "openai/gpt-6-luna",
			); !containsEffort(got, "high") {
				t.Errorf("responses options missing high: %v", got)
			}
		})
	}
}

func TestReasoningOptions_Ollama_Empty(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	if got := ReasoningOptions(cfg, "gpt-6-luna"); len(got) != 0 {
		t.Errorf("want no options, got %v", got)
	}
}

func TestReasoningOptions_IncludesConfiguredOverride(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Models = map[string]config.ModelOverride{
		"custom": {ReasoningEffort: "high"},
	}
	if got := ReasoningOptions(cfg, "custom"); len(got) != 1 ||
		got[0] != "high" {
		t.Errorf("want configured high option, got %v", got)
	}
}

func TestEffectiveReasoningEffort_Precedence(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"
	cfg.OpenAI.ReasoningEffort = "medium"
	cfg.Models = map[string]config.ModelOverride{
		"gpt-6-luna": {ReasoningEffort: "high"},
	}
	if got := EffectiveReasoningEffort(cfg, "gpt-6-luna"); got != "high" {
		t.Errorf("want model override high, got %q", got)
	}
	delete(cfg.Models, "gpt-6-luna")
	if got := EffectiveReasoningEffort(cfg, "gpt-6-luna"); got != "medium" {
		t.Errorf("want provider setting medium, got %q", got)
	}
}

func containsEffort(options []string, want string) bool {
	for _, option := range options {
		if option == want {
			return true
		}
	}
	return false
}
