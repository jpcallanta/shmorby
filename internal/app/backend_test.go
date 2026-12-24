package app

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"shmorby/internal/backend"
	"shmorby/internal/llm"
	"shmorby/internal/secret"
	"shmorby/internal/session"
	"shmorby/internal/tools"
)

type testProvider struct{}

func (testProvider) Name() string { return "test" }

func (testProvider) Chat(
	context.Context,
	llm.ChatRequest,
) (llm.ChatResponse, error) {
	return llm.ChatResponse{
		Message: llm.Message{Role: "assistant", Content: "hello"},
	}, nil
}

func (testProvider) ChatStream(
	ctx context.Context,
	_ llm.ChatRequest,
) (<-chan llm.StreamEvent, error) {
	stream := make(chan llm.StreamEvent, 4)
	stream <- llm.StreamEvent{Type: "reasoning", Delta: "thinking"}
	stream <- llm.StreamEvent{Type: "text", Delta: "hello"}
	stream <- llm.StreamEvent{
		Type:    "usage",
		Content: `{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}`,
	}
	stream <- llm.StreamEvent{Done: true}
	close(stream)
	return stream, nil
}

func (testProvider) ModelInfo(
	context.Context,
	string,
) (llm.ModelInfo, error) {
	return llm.ModelInfo{}, nil
}

func TestInProcess_PublishesConfigUpdated(t *testing.T) {
	impl := NewBackend(Config{MaxIterations: 1})
	events, err := impl.Subscribe(context.Background(), backend.EventFilter{})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	data := json.RawMessage(`{"key":"context.mode","value_redacted":"auto"}`)
	if err := impl.PublishConfigUpdated("session-config", data); err != nil {
		t.Fatalf("PublishConfigUpdated: %v", err)
	}
	got := receiveAppEvent(t, events)
	if got.Type != backend.EventConfigUpdated ||
		got.SessionID != "session-config" || string(got.Data) != string(data) {
		t.Errorf("event = %+v, want config.updated with data", got)
	}
}

func TestInProcess_SubmitInputPublishesContractEvents(t *testing.T) {
	store, err := session.NewStore(filepath.Join(t.TempDir(), "sessions.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	impl := NewBackend(Config{
		Provider:      testProvider{},
		ProviderName:  "test",
		SessionStore:  store,
		Mode:          "chat",
		Model:         "model-test",
		MaxIterations: 2,
	})
	events, err := impl.Subscribe(context.Background(), backend.EventFilter{})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	created, err := impl.CreateSession(context.Background(), backend.SessionSpec{
		Directory: t.TempDir(),
		AgentMode: "chat",
		Provider:  "test",
		Model:     "model-test",
	})
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	createdEvent := receiveAppEvent(t, events)
	if createdEvent.Type != backend.EventSessionCreated ||
		createdEvent.SessionID != created.Meta.ID {
		t.Fatalf("unexpected creation event: %+v", createdEvent)
	}
	impl.mu.Lock()
	delete(impl.sessions, created.Meta.ID)
	impl.mu.Unlock()

	id, err := impl.SubmitInput(context.Background(), created.Meta.ID,
		backend.Input{
			ID: "input-1", Text: "say hello", Stream: true,
		})
	if err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	if id != backend.InputID("input-1") {
		t.Fatalf("want input ID input-1, got %q", id)
	}

	seen := make(map[backend.EventType]bool)
	ids := map[string]bool{createdEvent.ID: true}
	for !seen[backend.EventMessageCreated] ||
		!seen[backend.EventSessionUpdated] {
		event := receiveAppEvent(t, events)
		if event.InputID != string(id) {
			t.Fatalf("event input ID = %q, want %q", event.InputID, id)
		}
		if ids[event.ID] {
			t.Fatalf("duplicate event ID %q", event.ID)
		}
		ids[event.ID] = true
		seen[event.Type] = true
		if event.Type == backend.EventMessageCreated {
			var data backend.MessageEventData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("decode message event: %v", err)
			}
			if data.Role != "assistant" || data.Content != "hello" {
				t.Fatalf("unexpected message data: %+v", data)
			}
		}
	}
	for _, eventType := range []backend.EventType{
		backend.EventInputAccepted,
		backend.EventTextDelta,
		backend.EventReasoningDelta,
		backend.EventUsageUpdated,
		backend.EventMessageCreated,
		backend.EventSessionUpdated,
	} {
		if !seen[eventType] {
			t.Errorf("missing %s event", eventType)
		}
	}

	got, err := impl.GetSession(context.Background(), created.Meta.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Meta.Provider != "test" || len(got.Messages) != 2 {
		t.Fatalf("unexpected session snapshot: %+v", got)
	}
	if got.Messages[0].InputID != string(id) ||
		got.Messages[1].Content != "hello" {
		t.Fatalf("unexpected transcript: %+v", got.Messages)
	}
	persisted, _, err := store.Load(created.Meta.ID)
	if err != nil {
		t.Fatalf("Load persisted session: %v", err)
	}
	if len(persisted.Messages()) != 2 {
		t.Fatalf("persisted message count = %d, want 2",
			len(persisted.Messages()))
	}

	rows, err := impl.ListSessions(context.Background(), backend.SessionFilter{
		Directory: created.Meta.Directory,
	})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(rows) != 1 || rows[0].Meta.ID != created.Meta.ID {
		t.Fatalf("unexpected sessions: %+v", rows)
	}
}

func TestInProcess_SubmitInput_NonStreamingEmitsFinalOnly(t *testing.T) {
	sess := session.New()
	impl := NewBackend(Config{
		Provider: testProvider{},
		Session:  sess,
		Mode:     "chat",
		Model:    "model-test",
	})
	events, err := impl.Subscribe(context.Background(), backend.EventFilter{
		SessionID: sess.ID(),
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}
	if _, err := impl.SubmitInput(context.Background(), sess.ID(),
		backend.Input{ID: "input-2", Text: "say hello"}); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}

	seenTextDelta := false
	for {
		event := receiveAppEvent(t, events)
		if event.Type == backend.EventTextDelta {
			seenTextDelta = true
		}
		if event.Type == backend.EventMessageCreated {
			var data backend.MessageEventData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("decode message event: %v", err)
			}
			if data.Content != "hello" {
				t.Fatalf("reply = %q, want hello", data.Content)
			}
			break
		}
	}
	if seenTextDelta {
		t.Fatal("non-streaming input emitted text deltas")
	}
}

func TestInProcess_SubmitInputPublishesTerminalErrorEvents(
	t *testing.T,
) {
	tests := []struct {
		name      string
		provider  llm.Provider
		cancelled bool
		want      backend.EventType
	}{
		{
			name:     "provider failure",
			provider: failingProvider{},
			want:     backend.EventInputFailed,
		},
		{
			name:      "cancelled context",
			provider:  failingProvider{},
			cancelled: true,
			want:      backend.EventInputCancelled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess := session.New()
			impl := NewBackend(Config{
				Provider: tt.provider,
				Session:  sess,
				Mode:     "chat",
				Model:    "model-test",
			})
			events, err := impl.Subscribe(context.Background(),
				backend.EventFilter{SessionID: sess.ID()})
			if err != nil {
				t.Fatalf("Subscribe: %v", err)
			}

			ctx := context.Background()
			if tt.cancelled {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			if _, err := impl.SubmitInput(ctx, sess.ID(), backend.Input{
				ID: "input-error", Text: "fail",
			}); err == nil {
				t.Fatal("SubmitInput succeeded, want error")
			}

			for {
				event := receiveAppEvent(t, events)
				if event.Type != tt.want {
					continue
				}
				var data map[string]string
				if err := json.Unmarshal(event.Data, &data); err != nil {
					t.Fatalf("decode terminal event: %v", err)
				}
				if data["error"] == "" {
					t.Fatal("terminal event has no error payload")
				}

				break
			}
		})
	}
}

func TestInProcess_InMemorySessionMetadataIsPerSession(t *testing.T) {
	impl := NewBackend(Config{
		Mode: "operate", Model: "default-model",
	})
	first, err := impl.CreateSession(context.Background(), backend.SessionSpec{
		Directory: "/one", AgentMode: "diagnose",
		Provider: "provider-one", Model: "model-one",
	})
	if err != nil {
		t.Fatalf("CreateSession first: %v", err)
	}
	_, err = impl.CreateSession(context.Background(), backend.SessionSpec{
		Directory: "/two", AgentMode: "chat",
		Provider: "provider-two", Model: "model-two",
	})
	if err != nil {
		t.Fatalf("CreateSession second: %v", err)
	}

	rows, err := impl.ListSessions(context.Background(), backend.SessionFilter{
		Directory: "/one",
	})
	if err != nil {
		t.Fatalf("ListSessions: %v", err)
	}
	if len(rows) != 1 || rows[0].Meta.ID != first.Meta.ID ||
		rows[0].Meta.AgentMode != "diagnose" ||
		rows[0].Meta.Model != "model-one" {
		t.Fatalf("unexpected filtered sessions: %+v", rows)
	}
	got, err := impl.GetSession(context.Background(), first.Meta.ID)
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if got.Meta.Directory != "/one" || got.Meta.Provider != "provider-one" ||
		got.Meta.AgentMode != "diagnose" || got.Meta.Model != "model-one" {
		t.Fatalf("unexpected session metadata: %+v", got.Meta)
	}
}

func receiveAppEvent(t *testing.T, events <-chan backend.Event) backend.Event {
	t.Helper()
	select {
	case event, ok := <-events:
		if !ok {
			t.Fatal("event stream closed unexpectedly")
		}
		return event
	case <-time.After(time.Second * 2):
		t.Fatal("timed out waiting for backend event")
		return backend.Event{}
	}
}

// secretProbeTool reports whether a secret handler is on ctx.
type secretProbeTool struct {
	seen chan bool
}

type failingProvider struct{}

func (failingProvider) Name() string { return "failing" }

func (failingProvider) Chat(
	context.Context, llm.ChatRequest,
) (llm.ChatResponse, error) {
	return llm.ChatResponse{}, errors.New("provider failed")
}

func (failingProvider) ChatStream(
	context.Context, llm.ChatRequest,
) (<-chan llm.StreamEvent, error) {
	return nil, errors.New("provider failed")
}

func (failingProvider) ModelInfo(
	context.Context, string,
) (llm.ModelInfo, error) {
	return llm.ModelInfo{}, nil
}

func (s *secretProbeTool) Name() string { return "secret_probe" }

func (s *secretProbeTool) Description() string { return "probe" }

func (s *secretProbeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}

func (s *secretProbeTool) PermLevel() string { return "allow" }

func (s *secretProbeTool) Run(
	ctx context.Context, _ json.RawMessage,
) (string, error) {
	s.seen <- secret.HandlerFrom(ctx) != nil

	return "ok", nil
}

// toolStepProvider requests a tool call until a tool result is
// present in the conversation.
type toolStepProvider struct{}

func (p *toolStepProvider) Name() string { return "test" }

func (p *toolStepProvider) Chat(
	_ context.Context, req llm.ChatRequest,
) (llm.ChatResponse, error) {
	if len(req.Messages) > 0 {
		last := req.Messages[len(req.Messages)-1]
		if last.Role == "tool" {
			return llm.ChatResponse{
				Message: llm.Message{
					Role: "assistant", Content: "done",
				},
			}, nil
		}
	}

	return llm.ChatResponse{
		Message: llm.Message{Role: "assistant"},
		ToolCalls: []llm.ToolCall{{
			ID: "c1", Name: "secret_probe", Args: `{}`,
		}},
	}, nil
}

func (p *toolStepProvider) ChatStream(
	context.Context, llm.ChatRequest,
) (<-chan llm.StreamEvent, error) {
	return nil, nil
}

func (p *toolStepProvider) ModelInfo(
	context.Context, string,
) (llm.ModelInfo, error) {
	return llm.ModelInfo{}, nil
}

// TestInProcess_SubmitInput_SecretHandlerOnContext checks the handler
// reaches tools through the turn context.
func TestInProcess_SubmitInput_SecretHandlerOnContext(t *testing.T) {
	store, err := session.NewStore(
		filepath.Join(t.TempDir(), "sessions.db"),
	)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer store.Close()

	probe := &secretProbeTool{seen: make(chan bool, 4)}
	reg := tools.NewRegistry()
	if err := reg.Register(probe); err != nil {
		t.Fatalf("Register: %v", err)
	}

	impl := NewBackend(Config{
		Provider:      &toolStepProvider{},
		ProviderName:  "test",
		SessionStore:  store,
		Registry:      reg,
		Mode:          "operate",
		Model:         "model-test",
		MaxIterations: 3,
	})
	sess, err := impl.CreateSession(
		context.Background(), backend.SessionSpec{
			Directory: t.TempDir(),
			AgentMode: "operate",
			Provider:  "test",
			Model:     "model-test",
		},
	)
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	handler := func(
		context.Context, secret.Prompt,
	) (secret.Response, error) {
		return secret.Response{Value: []byte("x")}, nil
	}
	if _, err := impl.SubmitInput(
		context.Background(), sess.Meta.ID, backend.Input{
			Text:          "go",
			SecretHandler: handler,
		},
	); err != nil {
		t.Fatalf("SubmitInput: %v", err)
	}
	if seen := <-probe.seen; !seen {
		t.Error("secret handler missing from tool context")
	}

	if _, err := impl.SubmitInput(
		context.Background(), sess.Meta.ID,
		backend.Input{Text: "go again"},
	); err != nil {
		t.Fatalf("SubmitInput without handler: %v", err)
	}
	if seen := <-probe.seen; seen {
		t.Error("nil handler should not be installed")
	}
}
