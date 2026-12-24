package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"shmorby/internal/app"
	"shmorby/internal/backend"
	"shmorby/internal/session"
)

func TestFromEnv_RequiresHerdrEnvironment(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "environment marker", key: "HERDR_ENV", value: "true"},
		{name: "binary", key: "HERDR_BIN_PATH"},
		{name: "pane", key: "HERDR_PANE_ID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HERDR_ENV", "1")
			t.Setenv("HERDR_BIN_PATH", "/tmp/herdr")
			t.Setenv("HERDR_PANE_ID", "pane-1")
			t.Setenv(tt.key, tt.value)

			if got := FromEnv(Options{}); got != nil {
				t.Fatal("FromEnv returned a reporter without required env")
			}
		})
	}

	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_BIN_PATH", "/tmp/herdr")
	t.Setenv("HERDR_PANE_ID", "pane-1")
	if got := FromEnv(Options{}); got == nil {
		t.Fatal("FromEnv returned nil with required env")
	}
}

func TestStateFor_MapsBackendEvents(t *testing.T) {
	tests := []struct {
		event   backend.Event
		state   State
		message string
		ok      bool
	}{
		{event: backend.Event{Type: backend.EventInputAccepted},
			state: StateWorking, ok: true},
		{event: backend.Event{
			Type: backend.EventApprovalRequested,
			Data: json.RawMessage(
				`{"tool":"shell","command":"secret"}`,
			),
		}, state: StateBlocked, message: "approval required: shell", ok: true},
		{event: backend.Event{Type: backend.EventApprovalDecided},
			state: StateWorking, ok: true},
		{event: backend.Event{Type: backend.EventApprovalExpired},
			state: StateWorking, ok: true},
		{event: backend.Event{Type: backend.EventMessageCreated},
			state: StateIdle, ok: true},
		{event: backend.Event{Type: backend.EventInputCancelled},
			state: StateIdle, ok: true},
		{event: backend.Event{Type: backend.EventInputFailed},
			state: StateIdle, ok: true},
		{event: backend.Event{Type: backend.EventTextDelta}},
	}
	for _, tt := range tests {
		state, message, ok := stateFor(tt.event)
		if state != tt.state || message != tt.message || ok != tt.ok {
			t.Errorf("stateFor(%s) = %q, %q, %t; want %q, %q, %t",
				tt.event.Type, state, message, ok,
				tt.state, tt.message, tt.ok)
		}
	}
}

func TestReporter_ReportsBackendTransitions(t *testing.T) {
	setHerdrEnv(t)
	opts := Options{
		SessionID:    "session-1",
		SessionKnown: true,
		Resumable:    true,
		Command:      "shmorby",
	}
	r := FromEnv(opts)
	calls := make(chan []string, 8)
	r.run = func(_ context.Context, _ string, args ...string) error {
		calls <- append([]string(nil), args...)
		return nil
	}
	events := make(chan backend.Event, 8)
	source := &reportEventSource{events: events}
	r.Start(context.Background(), source)

	assertReportState(t, <-calls, StateIdle, "")
	transitions := []struct {
		event   backend.Event
		state   State
		message string
	}{
		{event: backend.Event{Type: backend.EventInputAccepted},
			state: StateWorking},
		{event: backend.Event{
			Type: backend.EventApprovalRequested,
			Data: json.RawMessage(`{"tool":"shell"}`),
		}, state: StateBlocked, message: "approval required: shell"},
		{event: backend.Event{Type: backend.EventApprovalDecided},
			state: StateWorking},
		{event: backend.Event{Type: backend.EventMessageCreated},
			state: StateIdle},
	}
	for _, transition := range transitions {
		events <- transition.event
		assertReportState(t, <-calls, transition.state, transition.message)
		if transition.event.Type == backend.EventInputAccepted {
			r.resumeCh <- struct{}{}
			assertReportState(t, <-calls, StateWorking, "")
		}
	}
	r.Close()
	if got := <-calls; got[1] != "release-agent" {
		t.Fatalf("release command = %#v, want release-agent", got)
	}
	if source.filter.SessionID != "session-1" {
		t.Fatalf("subscription session = %q, want session-1",
			source.filter.SessionID)
	}
}

func TestReporter_MessageCreatedEnablesResumeArgs(t *testing.T) {
	setHerdrEnv(t)
	opts := Options{
		SessionID:    "session-1",
		Resumable:    true,
		Command:      "shmorby",
		ConfigFile:   "/tmp/config.yaml",
		ScopeFile:    "/tmp/scope.md",
		SystemPrompt: "/tmp/prompt.md",
		NoTUI:        true,
	}
	r := FromEnv(opts)
	calls := make(chan []string, 1)
	r.run = func(_ context.Context, _ string, args ...string) error {
		calls <- append([]string(nil), args...)
		return nil
	}
	r.now = func() time.Time { return time.Unix(0, 0) }
	r.report(context.Background(), update{state: StateIdle})
	initial := <-calls
	if containsArgs(initial, "--agent-session-id") ||
		containsArgs(initial, "--", "shmorby") {
		t.Fatalf("initial report has premature resume data: %#v", initial)
	}

	r.handleEvent(backend.Event{Type: backend.EventMessageCreated})
	if !r.sessionKnown {
		t.Fatal("SessionKnown is false after message.created")
	}
	r.report(context.Background(), update{state: StateIdle})
	got := <-calls
	want := []string{
		"pane", "report-agent", "pane-1",
		"--source", "shmorby",
		"--agent", "shmorby",
		"--state", "idle",
		"--seq", "2",
		"--agent-session-id", "session-1",
		"--", "shmorby", "--session", "session-1",
		"--config", "/tmp/config.yaml",
		"--scope-file", "/tmp/scope.md",
		"--system-prompt-file", "/tmp/prompt.md",
		"--no-tui",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args = %#v, want %#v", got, want)
	}
}

func TestResumeArgv_BuildsSessionCommand(t *testing.T) {
	got := ResumeArgv(Options{
		SessionID:    "session-1",
		Resumable:    true,
		Command:      "shmorby",
		ConfigFile:   "/tmp/config.yaml",
		ScopeFile:    "/tmp/scope.md",
		SystemPrompt: "/tmp/prompt.md",
		NoTUI:        true,
	})
	want := []string{
		"shmorby", "--session", "session-1",
		"--config", "/tmp/config.yaml",
		"--scope-file", "/tmp/scope.md",
		"--system-prompt-file", "/tmp/prompt.md",
		"--no-tui",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ResumeArgv = %#v, want %#v", got, want)
	}
	if err := ValidateResume(got); err != nil {
		t.Fatalf("ValidateResume: %v", err)
	}
}

func TestValidateResume_RejectsInvalidArgv(t *testing.T) {
	tests := []struct {
		name string
		argv []string
	}{
		{name: "empty"},
		{name: "path command", argv: []string{"./shmorby"}},
		{name: "windows path", argv: []string{`C:\shmorby`}},
		{name: "apostrophe", argv: []string{"shmorby", "it's"}},
		{name: "control", argv: []string{"shmorby", "line\nbreak"}},
		{name: "too many args", argv: make([]string, 65)},
		{name: "too many bytes", argv: []string{
			"shmorby", strings.Repeat("x", 8*1024),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateResume(tt.argv); err == nil {
				t.Fatal("ValidateResume succeeded, want error")
			}
		})
	}
}

func TestSanitizeMessage_StripsControlsAndCapsRunes(t *testing.T) {
	message := "\tapproval\n required\x00: " + strings.Repeat("界", 90)
	got := sanitizeMessage(message)
	if strings.ContainsAny(got, "\n\t\x00") {
		t.Fatalf("message contains control characters: %q", got)
	}
	if len([]rune(got)) != 80 {
		t.Fatalf("message rune count = %d, want 80", len([]rune(got)))
	}
	if !strings.HasPrefix(got, "approval required:") {
		t.Fatalf("message = %q, want collapsed whitespace", got)
	}
}

func TestReporter_QueueKeepsLatestState(t *testing.T) {
	r := &Reporter{updates: make(chan update, 1)}
	r.mu.Lock()
	r.enqueueLocked(update{state: StateWorking})
	r.enqueueLocked(update{state: StateBlocked, message: "approval required"})
	r.mu.Unlock()

	if got := <-r.updates; got.state != StateBlocked ||
		got.message != "approval required" {
		t.Fatalf("queued update = %+v, want latest blocked state", got)
	}
}

func TestReporter_SequenceAlwaysIncreases(t *testing.T) {
	times := []time.Time{
		time.Unix(10, 0), time.Unix(9, 0), time.Unix(8, 0),
	}
	index := 0
	r := &Reporter{now: func() time.Time {
		value := times[index]
		index++
		return value
	}}
	first := r.nextSequence()
	second := r.nextSequence()
	third := r.nextSequence()
	if first >= second || second >= third {
		t.Fatalf("sequences = %d, %d, %d; want strictly increasing",
			first, second, third)
	}
}

func TestReporter_CloseReleasesPaneOnce(t *testing.T) {
	setHerdrEnv(t)
	sess := session.New()
	r := FromEnv(Options{SessionID: sess.ID()})
	calls := make(chan []string, 3)
	r.run = func(_ context.Context, _ string, args ...string) error {
		calls <- append([]string(nil), args...)
		return nil
	}
	fixedTime := time.Unix(10, 0)
	r.now = func() time.Time { return fixedTime }
	r.Start(context.Background(), app.NewBackend(app.Config{Session: sess}))

	report := <-calls
	if report[1] != "report-agent" {
		t.Fatalf("first command = %#v, want report-agent", report)
	}
	r.Close()
	release := <-calls
	if release[1] != "release-agent" {
		t.Fatalf("second command = %#v, want release-agent", release)
	}
	if got, want := release[len(release)-1], "10000000001"; got != want {
		t.Fatalf("release seq = %q, want %q", got, want)
	}
	r.Close()
	select {
	case call := <-calls:
		t.Fatalf("unexpected extra command: %#v", call)
	case <-time.After(20 * time.Millisecond):
	}
}

func TestReporter_CloseBeforeStartDoesNothing(t *testing.T) {
	setHerdrEnv(t)
	r := FromEnv(Options{})
	calls := 0
	r.run = func(context.Context, string, ...string) error {
		calls++
		return nil
	}
	r.Close()
	if calls != 0 {
		t.Fatalf("runner called %d times, want 0", calls)
	}
}

func TestCommandName_OmitsUnavailableCommand(t *testing.T) {
	originalArgs := os.Args
	os.Args = []string{"shmorby-command-not-on-path"}
	defer func() { os.Args = originalArgs }()
	t.Setenv("PATH", t.TempDir())

	if got := CommandName(); got != "" {
		t.Fatalf("CommandName = %q, want empty", got)
	}
}

func TestRunCommand_ExecutesExecutable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatalf("Executable: %v", err)
	}
	if err := runCommand(
		context.Background(), executable, "-test.run=^TestRunCommandHelper$",
	); err != nil {
		t.Fatalf("runCommand: %v", err)
	}
}

func TestRunCommandHelper(t *testing.T) {}

func TestReporter_ReportFailureIsIgnored(t *testing.T) {
	setHerdrEnv(t)
	r := FromEnv(Options{})
	r.run = func(context.Context, string, ...string) error {
		return errors.New("Herdr unavailable")
	}
	r.report(context.Background(), update{state: StateWorking})
}

type reportEventSource struct {
	backend.Backend
	events chan backend.Event
	filter backend.EventFilter
}

func (b *reportEventSource) Subscribe(
	_ context.Context,
	filter backend.EventFilter,
) (<-chan backend.Event, error) {
	b.filter = filter
	return b.events, nil
}

func assertReportState(
	t *testing.T,
	args []string,
	state State,
	message string,
) {
	t.Helper()
	want := []string{
		"pane", "report-agent", "pane-1",
		"--source", "shmorby",
		"--agent", "shmorby",
		"--state", string(state),
	}
	if message != "" {
		want = append(want, "--seq")
		if !containsArgs(args, "--message", message) {
			t.Fatalf("report args %#v lack message %q", args, message)
		}
	} else if !containsArgs(args, "--seq") {
		t.Fatalf("report args %#v lack --seq", args)
	}
	for i, arg := range want {
		if i >= len(args) || args[i] != arg {
			t.Fatalf("report args = %#v, want prefix %#v", args, want)
		}
	}
}

func containsArgs(args []string, pair ...string) bool {
	for i := 0; i+len(pair) <= len(args); i++ {
		if reflect.DeepEqual(args[i:i+len(pair)], pair) {
			return true
		}
	}

	return false
}

func setHerdrEnv(t *testing.T) {
	t.Helper()
	t.Setenv("HERDR_ENV", "1")
	t.Setenv("HERDR_BIN_PATH", "/tmp/herdr")
	t.Setenv("HERDR_PANE_ID", "pane-1")
}
