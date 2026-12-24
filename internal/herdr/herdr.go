// Package herdr reports shmorby state to a Herdr pane.
package herdr

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"

	"shmorby/internal/backend"
)

const reportTimeout = 750 * time.Millisecond

type State string

const (
	StateIdle    State = "idle"
	StateWorking State = "working"
	StateBlocked State = "blocked"
)

type Options struct {
	SessionID    string
	SessionKnown bool
	Resumable    bool
	Command      string
	ConfigFile   string
	ScopeFile    string
	SystemPrompt string
	NoTUI        bool
}

type update struct {
	state   State
	message string
}

type commandRunner func(context.Context, string, ...string) error

type Reporter struct {
	binary string
	pane   string
	opts   Options
	resume []string
	run    commandRunner
	now    func() time.Time

	mu           sync.Mutex
	started      bool
	closed       bool
	sessionKnown bool
	last         update
	hasLast      bool
	lastSeq      int64
	updates      chan update
	cancel       context.CancelFunc
	workerDone   chan struct{}
	listenerDone chan struct{}
	resumeCh     chan struct{}
	stopResume   func()
}

// Returns nil unless shmorby is running inside a configured Herdr pane.
func FromEnv(opts Options) *Reporter {
	if os.Getenv("HERDR_ENV") != "1" {
		return nil
	}
	binary := os.Getenv("HERDR_BIN_PATH")
	pane := os.Getenv("HERDR_PANE_ID")
	if binary == "" || pane == "" {
		return nil
	}

	r := &Reporter{
		binary:       binary,
		pane:         pane,
		opts:         opts,
		run:          runCommand,
		now:          time.Now,
		sessionKnown: opts.SessionKnown,
		updates:      make(chan update, 1),
	}
	if opts.Resumable {
		argv := ResumeArgv(opts)
		if err := ValidateResume(argv); err != nil {
			slog.Debug("Herdr resume command omitted", "err", err)
		} else {
			r.resume = argv
		}
	}

	return r
}

// Subscribes to root-session events and reports the initial state.
func (r *Reporter) Start(ctx context.Context, b backend.Backend) {
	if ctx == nil {
		ctx = context.Background()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.started || r.closed {
		return
	}
	r.started = true
	ctx, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	r.workerDone = make(chan struct{})
	r.listenerDone = make(chan struct{})
	r.resumeCh = make(chan struct{}, 1)
	r.stopResume = notifyResume(r.resumeCh)

	var events <-chan backend.Event
	if b != nil {
		var err error
		events, err = b.Subscribe(ctx, backend.EventFilter{
			SessionID: r.opts.SessionID,
			Types: []backend.EventType{
				backend.EventInputAccepted,
				backend.EventApprovalRequested,
				backend.EventApprovalDecided,
				backend.EventApprovalExpired,
				backend.EventMessageCreated,
				backend.EventInputCancelled,
				backend.EventInputFailed,
			},
		})
		if err != nil {
			slog.Debug("Herdr event subscription failed", "err", err)
		}
	}

	go r.runWorker(ctx)
	go r.listen(ctx, events)
	r.enqueueLocked(update{state: StateIdle})
}

// Stops reporting and releases the pane.
func (r *Reporter) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	if !r.started {
		r.mu.Unlock()
		return
	}
	cancel := r.cancel
	workerDone := r.workerDone
	listenerDone := r.listenerDone
	stopResume := r.stopResume
	r.mu.Unlock()

	cancel()
	<-listenerDone
	<-workerDone

	seq := r.nextSequence()
	args := []string{
		"pane", "release-agent", r.pane,
		"--source", "shmorby",
		"--agent", "shmorby",
		"--seq", strconv.FormatInt(seq, 10),
	}
	ctx, releaseCancel := context.WithTimeout(
		context.Background(), reportTimeout,
	)
	if err := r.run(ctx, r.binary, args...); err != nil {
		slog.Debug("Herdr release failed", "err", err)
	}
	releaseCancel()
	if stopResume != nil {
		stopResume()
	}
}

// Listens for root-session events and suspend-resume notifications.
func (r *Reporter) listen(
	ctx context.Context,
	events <-chan backend.Event,
) {
	defer close(r.listenerDone)
	for {
		select {
		case event, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			r.handleEvent(event)
		case <-r.resumeCh:
			r.enqueueLast()
		case <-ctx.Done():
			return
		}
	}
}

// Maps a backend event and queues its corresponding state.
func (r *Reporter) handleEvent(event backend.Event) {
	state, message, ok := stateFor(event)
	if !ok {
		return
	}

	r.mu.Lock()
	if event.Type == backend.EventMessageCreated {
		r.sessionKnown = true
	}
	r.enqueueLocked(update{state: state, message: message})
	r.mu.Unlock()
}

// Requeues the last state after process resume.
func (r *Reporter) enqueueLast() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.hasLast {
		r.enqueueLocked(r.last)
	}
}

// Replaces any queued state with the latest update.
func (r *Reporter) enqueueLocked(next update) {
	if r.closed {
		return
	}
	r.last = next
	r.hasLast = true
	select {
	case r.updates <- next:
	default:
		select {
		case <-r.updates:
		default:
		}
		select {
		case r.updates <- next:
		default:
		}
	}
}

// Sends queued state updates through the Herdr CLI.
func (r *Reporter) runWorker(ctx context.Context) {
	defer close(r.workerDone)
	for {
		select {
		case next := <-r.updates:
			if ctx.Err() != nil {
				return
			}
			r.report(ctx, next)
		case <-ctx.Done():
			return
		}
	}
}

// Reports one state update without surfacing CLI errors.
func (r *Reporter) report(ctx context.Context, next update) {
	r.mu.Lock()
	sessionID := ""
	var resume []string
	if r.opts.Resumable && r.sessionKnown {
		sessionID = r.opts.SessionID
		resume = r.resume
	}
	r.mu.Unlock()

	seq := r.nextSequence()
	args := reportArgs(r.pane, next, seq, sessionID, resume)
	reportCtx, cancel := context.WithTimeout(ctx, reportTimeout)
	defer cancel()
	if err := r.run(reportCtx, r.binary, args...); err != nil {
		slog.Debug("Herdr state report failed", "err", err)
	}
}

// Returns a strictly increasing sequence number.
func (r *Reporter) nextSequence() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	seq := r.now().UnixNano()
	if seq <= r.lastSeq {
		seq = r.lastSeq + 1
	}
	r.lastSeq = seq

	return seq
}

// Builds the Herdr CLI arguments for a state update.
func reportArgs(
	pane string,
	next update,
	seq int64,
	sessionID string,
	resume []string,
) []string {
	args := []string{
		"pane", "report-agent", pane,
		"--source", "shmorby",
		"--agent", "shmorby",
		"--state", string(next.state),
		"--seq", strconv.FormatInt(seq, 10),
	}
	if message := sanitizeMessage(next.message); message != "" {
		args = append(args, "--message", message)
	}
	if sessionID != "" {
		args = append(args, "--agent-session-id", sessionID)
	}
	if len(resume) > 0 {
		args = append(args, "--")
		args = append(args, resume...)
	}

	return args
}

// Maps supported backend events to Herdr state.
func stateFor(event backend.Event) (State, string, bool) {
	switch event.Type {
	case backend.EventInputAccepted:
		return StateWorking, "", true
	case backend.EventApprovalRequested:
		var data struct {
			Tool string `json:"tool"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil || data.Tool == "" {
			return StateBlocked, "approval required", true
		}
		return StateBlocked, "approval required: " + data.Tool, true
	case backend.EventApprovalDecided, backend.EventApprovalExpired:
		return StateWorking, "", true
	case backend.EventMessageCreated,
		backend.EventInputCancelled,
		backend.EventInputFailed:
		return StateIdle, "", true
	default:
		return "", "", false
	}
}

// Runs the Herdr CLI with output discarded.
func runCommand(ctx context.Context, binary string, args ...string) error {
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard

	return cmd.Run()
}
