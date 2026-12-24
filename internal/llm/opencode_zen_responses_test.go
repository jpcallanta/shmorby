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

// Checks explicit config wins over the model table, then auto routing.
func TestZenTransportFor(t *testing.T) {
	cases := []struct {
		name     string
		api      string
		model    string
		override string
		want     openAITransport
	}{
		{
			name: "auto zen responses model", model: "opencode/gpt-6.2-astra",
			want: openAITransportResponses,
		},
		{
			name:  "auto go responses model",
			model: "opencode-go/gpt-6.2-astra",
			want:  openAITransportResponses,
		},
		{
			name:  "auto snapshot responses model",
			model: "opencode/gpt-6.2-astra-2026-12-01",
			want:  openAITransportResponses,
		},
		{
			name: "auto chat model", model: "opencode/claude-sonnet-4-6",
			want: openAITransportChat,
		},
		{
			name: "explicit chat", api: openAIAPIChat,
			model: "opencode/gpt-6.2-astra",
			want:  openAITransportChat,
		},
		{
			name: "explicit responses", api: openAIAPIResponses,
			model: "opencode/claude-sonnet-4-6",
			want:  openAITransportResponses,
		},
		{
			name: "model override responses", api: openAIAPIChat,
			model:    "opencode/claude-sonnet-4-6",
			override: openAIAPIResponses,
			want:     openAITransportResponses,
		},
		{
			name: "model override chat", api: openAIAPIResponses,
			model:    "opencode/claude-sonnet-4-6",
			override: openAIAPIChat,
			want:     openAITransportChat,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.OpencodeZen.API = tc.api
			if tc.override != "" {
				cfg.Models = map[string]config.ModelOverride{
					tc.model: {API: tc.override},
				}
			}

			if got := zenTransportFor(cfg, tc.model); got != tc.want {
				t.Errorf("want transport %q, got %q", tc.want, got)
			}
		})
	}
}

// Checks Zen and Go Responses requests use the right paths, model IDs,
// headers, and privacy settings.
func TestOpencodeZenResponsesChat_RequestShape(t *testing.T) {
	cases := []struct {
		name            string
		model           string
		session         string
		wantPath        string
		wantModel       string
		wantSession     string
		wantContent     string
		wantTotalTokens int
	}{
		{
			name: "zen without session", model: "opencode/gpt-6.2-astra",
			wantPath: "/zen/v1/responses", wantModel: "gpt-6.2-astra",
			wantContent: "zen response", wantTotalTokens: 7,
		},
		{
			name: "zen with session", model: "opencode/gpt-6.2-astra",
			session:  "sess-zen",
			wantPath: "/zen/v1/responses", wantModel: "gpt-6.2-astra",
			wantSession: "sess-zen", wantContent: "zen response",
			wantTotalTokens: 7,
		},
		{
			name: "go with session", model: "opencode-go/gpt-6.2-astra",
			session:  "sess-go",
			wantPath: "/zen/go/v1/responses", wantModel: "gpt-6.2-astra",
			wantSession: "sess-go", wantContent: "go response",
			wantTotalTokens: 9,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var gotSession string
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					gotPath = r.URL.Path
					gotSession = r.Header.Get("X-Opencode-Session")

					var body responsesRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode request: %v", err)
					}
					if body.Model != tc.wantModel {
						t.Errorf(
							"want model %q, got %q",
							tc.wantModel, body.Model,
						)
					}
					if body.Stream || body.Store {
						t.Errorf(
							"want stream=false store=false, got %+v",
							body,
						)
					}
					if r.Header.Get("Authorization") != "Bearer zen-key" {
						t.Errorf(
							"want bearer auth, got %q",
							r.Header.Get("Authorization"),
						)
					}

					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"id":"resp_1",`+
						`"status":"completed","output":[{"type":`+
						`"message","content":[{"type":"output_text",`+
						`"text":%q}]}],"usage":{`+
						`"input_tokens":4,"output_tokens":5,`+
						`"total_tokens":%d}}`,
						tc.wantContent, tc.wantTotalTokens)
				},
			))
			defer srv.Close()

			p := newOpencodeZenProvider(
				srv.URL+"/zen", "zen-key", "", config.Config{},
			)
			if tc.session != "" {
				p.SetSessionID(tc.session)
			}

			resp, err := p.Chat(context.Background(), ChatRequest{
				Model:    tc.model,
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}

			if gotPath != tc.wantPath {
				t.Errorf("want path %q, got %q", tc.wantPath, gotPath)
			}
			if gotSession != tc.wantSession {
				t.Errorf(
					"want session %q, got %q",
					tc.wantSession, gotSession,
				)
			}
			if resp.Message.Content != tc.wantContent {
				t.Errorf(
					"want content %q, got %q",
					tc.wantContent, resp.Message.Content,
				)
			}
			if resp.FinishReason != "stop" {
				t.Errorf(
					"want finish reason stop, got %q",
					resp.FinishReason,
				)
			}
			if resp.Usage.TotalTokens != tc.wantTotalTokens {
				t.Errorf(
					"want %d total tokens, got %d",
					tc.wantTotalTokens, resp.Usage.TotalTokens,
				)
			}
		})
	}
}

// Checks non-streaming Go requests fail before HTTP without a session.
func TestOpencodeZenResponsesChat_GoMissingSession(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.WriteHeader(http.StatusNoContent)
		},
	))
	defer srv.Close()

	p := newOpencodeZenProvider(
		srv.URL+"/zen", "zen-key", "", config.Config{},
	)

	_, err := p.Chat(context.Background(), ChatRequest{
		Model:    "opencode-go/gpt-6.2-astra",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil || !strings.Contains(err.Error(), "X-Opencode-Session") {
		t.Errorf("want missing session error, got %v", err)
	}
	if requests != 0 {
		t.Errorf("want 0 HTTP requests, got %d", requests)
	}
}

// Checks streaming works for Zen and Go, and Go fails before HTTP when
// the required session ID is missing.
func TestOpencodeZenResponsesChatStream_SSE(t *testing.T) {
	const stream = "" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"status\":" +
		"\"completed\",\"usage\":{\"input_tokens\":4,\"output_tokens\":3," +
		"\"total_tokens\":7}}}\n\n"

	cases := []struct {
		name        string
		model       string
		session     string
		wantPath    string
		wantSession string
		wantErr     bool
	}{
		{
			name: "zen without session", model: "opencode/gpt-6.2-astra",
			wantPath: "/zen/v1/responses",
		},
		{
			name: "zen with session", model: "opencode/gpt-6.2-astra",
			session:  "sess-zen",
			wantPath: "/zen/v1/responses", wantSession: "sess-zen",
		},
		{
			name: "go with session", model: "opencode-go/gpt-6.2-astra",
			session:  "sess-go",
			wantPath: "/zen/go/v1/responses", wantSession: "sess-go",
		},
		{
			name: "go without session", model: "opencode-go/gpt-6.2-astra",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var requests int
			var gotPath string
			var gotSession string
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					requests++
					gotPath = r.URL.Path
					gotSession = r.Header.Get("X-Opencode-Session")

					var body responsesRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode request: %v", err)
					}
					if !body.Stream || body.Store {
						t.Errorf(
							"want stream=true store=false, got %+v",
							body,
						)
					}

					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte(stream))
				},
			))
			defer srv.Close()

			p := newOpencodeZenProvider(
				srv.URL+"/zen", "zen-key", "", config.Config{},
			)
			if tc.session != "" {
				p.SetSessionID(tc.session)
			}

			ch, err := p.ChatStream(context.Background(), ChatRequest{
				Model:    tc.model,
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected missing session error, got nil")
				}
				if !strings.Contains(err.Error(), "X-Opencode-Session") {
					t.Errorf("want session error, got %v", err)
				}
				if requests != 0 {
					t.Errorf("want 0 HTTP requests, got %d", requests)
				}
				return
			}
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

			if gotPath != tc.wantPath {
				t.Errorf("want path %q, got %q", tc.wantPath, gotPath)
			}
			if gotSession != tc.wantSession {
				t.Errorf(
					"want session %q, got %q",
					tc.wantSession, gotSession,
				)
			}
		})
	}
}

// Checks invalid opencode_zen.api values fail at provider construction.
func TestNewProvider_OpencodeZen_RejectsInvalidAPIConfig(t *testing.T) {
	cfg := config.Config{}
	cfg.Provider = "opencode_zen"
	cfg.OpencodeZen.APIKey = "zen-key"
	cfg.OpencodeZen.API = "completion"

	_, err := NewProvider(cfg)
	if err == nil || !strings.Contains(err.Error(), "opencode_zen.api") {
		t.Errorf("want invalid opencode_zen.api error, got %v", err)
	}
}

// Checks Responses HTTP failures keep a single provider prefix.
func TestOpencodeZenResponsesChat_HTTPErrorSinglePrefix(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(
				`{"error":{"message":"bad request"}}`,
			))
		},
	))
	defer srv.Close()

	p := newOpencodeZenProvider(
		srv.URL+"/zen", "zen-key", "", config.Config{},
	)

	_, err := p.Chat(context.Background(), ChatRequest{
		Model:    "opencode/gpt-6.2-astra",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err == nil {
		t.Fatal("expected HTTP error, got nil")
	}
	if got := strings.Count(err.Error(), "opencode_zen responses"); got != 1 {
		t.Errorf(
			"want one provider prefix, got %d: %v", got, err,
		)
	}
}

// Checks forced Chat Completions rejects tools on Responses-only models.
func TestOpencodeZen_ForcedChatResponsesOnlyToolError(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			requests++
			w.WriteHeader(http.StatusNoContent)
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpencodeZen.API = openAIAPIChat
	req := ChatRequest{
		Model:    "opencode/gpt-6.2-astra",
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []ToolDef{{Name: "shell"}},
	}

	calls := []struct {
		name string
		call func(*opencodeZenProvider) error
	}{
		{
			name: "chat",
			call: func(p *opencodeZenProvider) error {
				_, err := p.Chat(context.Background(), req)
				return err
			},
		},
		{
			name: "stream",
			call: func(p *opencodeZenProvider) error {
				_, err := p.ChatStream(context.Background(), req)
				return err
			},
		},
	}

	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			p := newOpencodeZenProvider(
				srv.URL+"/zen", "zen-key", "", cfg,
			)

			err := tc.call(p)
			var capabilityErr *OpencodeZenToolCapabilityError
			if !errors.As(err, &capabilityErr) {
				t.Fatalf("want typed capability error, got %v", err)
			}
			if !strings.Contains(err.Error(), "opencode_zen.api") {
				t.Errorf("want actionable error, got %v", err)
			}
		})
	}

	if requests != 0 {
		t.Errorf("want 0 HTTP requests, got %d", requests)
	}
}

// Checks forced Chat Completions reports no tool support in model info.
func TestOpencodeZenModelInfo_ForcedChatResponsesOnly(t *testing.T) {
	resetModelInfoCache()
	defer resetModelInfoCache()

	srv := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-6.2-astra",` +
				`"context_length":1050000}]}`))
		},
	))
	defer srv.Close()

	cfg := config.Config{}
	cfg.OpencodeZen.API = openAIAPIChat
	p := newOpencodeZenProvider(
		srv.URL+"/zen", "zen-key", "", cfg,
	)

	info, err := p.ModelInfo(
		context.Background(), "opencode/gpt-6.2-astra",
	)
	if err != nil {
		t.Fatalf("ModelInfo: %v", err)
	}
	if info.SupportsTools {
		t.Error("want SupportsTools false on forced chat")
	}
	if !strings.Contains(info.ToolCalling, "opencode_zen.api") {
		t.Errorf("want actionable tool calling info, got %q",
			info.ToolCalling)
	}
}

// Checks Responses models resolve per-model reasoning effort without
// leaking the unrelated openai.reasoning_effort setting.
func TestOpencodeZenResponsesChat_PerModelReasoningEffort(t *testing.T) {
	cases := []struct {
		name      string
		model     string
		overrides map[string]config.ModelOverride
		global    string
		want      string
	}{
		{
			name:  "runtime model override",
			model: "opencode-go/gpt-6.2-astra",
			overrides: map[string]config.ModelOverride{
				"opencode-go/gpt-6.2-astra": {ReasoningEffort: "high"},
			},
			global: "low",
			want:   "high",
		},
		{
			name:  "bare model override",
			model: "opencode/gpt-6.2-astra",
			overrides: map[string]config.ModelOverride{
				"gpt-6.2-astra": {ReasoningEffort: "medium"},
			},
			want: "medium",
		},
		{
			name:   "global ignored",
			model:  "opencode/gpt-6.2-astra",
			global: "low",
			want:   "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotEffort string
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					var body responsesRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode request: %v", err)
					}
					if body.Reasoning != nil {
						gotEffort = body.Reasoning.Effort
					}

					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write([]byte(
						`{"status":"completed","output":[]}`,
					))
				},
			))
			defer srv.Close()

			cfg := config.Config{Models: tc.overrides}
			cfg.OpenAI.ReasoningEffort = tc.global
			p := newOpencodeZenProvider(
				srv.URL+"/zen", "zen-key", "", cfg,
			)
			p.SetSessionID("sess-go")

			_, err := p.Chat(context.Background(), ChatRequest{
				Model:    tc.model,
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if gotEffort != tc.want {
				t.Errorf(
					"want reasoning effort %q, got %q",
					tc.want, gotEffort,
				)
			}
		})
	}
}

// Checks Chat Completions streaming uses the right paths, stripped model
// IDs, and session headers for Zen and Go.
func TestOpencodeZenChatStream_ChatTransportSSE(t *testing.T) {
	cases := []struct {
		name        string
		model       string
		session     string
		wantPath    string
		wantModel   string
		wantSession string
	}{
		{
			name: "zen chat", model: "opencode/claude-sonnet-4-6",
			wantPath:  "/zen/v1/chat/completions",
			wantModel: "claude-sonnet-4-6",
		},
		{
			name: "go chat", model: "opencode-go/gpt-5.4",
			session:   "sess-go",
			wantPath:  "/zen/go/v1/chat/completions",
			wantModel: "gpt-5.4", wantSession: "sess-go",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotPath string
			var gotSession string
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					gotPath = r.URL.Path
					gotSession = r.Header.Get("X-Opencode-Session")

					var body openaiRequest
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Fatalf("decode request: %v", err)
					}
					if body.Model != tc.wantModel {
						t.Errorf(
							"want model %q, got %q",
							tc.wantModel, body.Model,
						)
					}
					if !body.Stream {
						t.Error("want stream true")
					}
					if body.StreamOptions == nil ||
						!body.StreamOptions.IncludeUsage {

						t.Error(
							"want stream_options.include_usage true",
						)
					}

					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":"+
						"{\"content\":\"hello\"},\"finish_reason\":null}]}\n\n")
					_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
				},
			))
			defer srv.Close()

			p := newOpencodeZenProvider(
				srv.URL+"/zen", "zen-key", "", config.Config{},
			)
			if tc.session != "" {
				p.SetSessionID(tc.session)
			}

			ch, err := p.ChatStream(context.Background(), ChatRequest{
				Model:    tc.model,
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
			if gotPath != tc.wantPath {
				t.Errorf("want %s, got %q", tc.wantPath, gotPath)
			}
			if gotSession != tc.wantSession {
				t.Errorf(
					"want session %q, got %q",
					tc.wantSession, gotSession,
				)
			}
		})
	}
}

// Checks Zen rejects invalid per-model reasoning-effort overrides.
func TestNewProvider_OpencodeZen_RejectsInvalidReasoningEffort(t *testing.T) {
	cfg := config.Config{}
	cfg.Provider = "opencode_zen"
	cfg.OpencodeZen.APIKey = "zen-key"
	cfg.Models = map[string]config.ModelOverride{
		"gpt-6.2-astra": {ReasoningEffort: "extreme"},
	}

	_, err := NewProvider(cfg)
	if err == nil ||
		!strings.Contains(
			err.Error(), "models.gpt-6.2-astra.reasoning_effort",
		) {

		t.Errorf("want invalid reasoning effort error, got %v", err)
	}
}

// Checks the OpenAI global effort setting is not validated for Zen.
func TestNewProvider_OpencodeZen_IgnoresGlobalOpenAIReasoningEffort(
	t *testing.T,
) {
	cfg := config.Config{}
	cfg.Provider = "opencode_zen"
	cfg.OpencodeZen.APIKey = "zen-key"
	cfg.OpenAI.ReasoningEffort = "extreme"

	if _, err := NewProvider(cfg); err != nil {
		t.Errorf("want global OpenAI effort ignored, got %v", err)
	}
}
