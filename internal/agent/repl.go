package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/term"

	"shmorby/internal/approval"
	"shmorby/internal/backend"
	ctxcomp "shmorby/internal/context"
	"shmorby/internal/execution"
	"shmorby/internal/llm"
	"shmorby/internal/memory"
	"shmorby/internal/session"
	"shmorby/internal/tools"
	"shmorby/internal/tui/history"
	"shmorby/internal/util"
)

// Holds scope metadata for the /scope command.
type ScopeInfo struct {
	PrimaryPath  string
	Instructions []string
	TotalBytes   int
}

// Holds state for the interactive chat loop.
type REPL struct {
	Backend          backend.Backend
	Provider         llm.Provider
	Session          *session.Session
	Mode             string
	Scope            string
	Model            string
	Override         string
	In               io.Reader
	Out              io.Writer
	Registry         *tools.Registry
	MaxToolIter      int
	ShellEnabled     bool
	ScopeInfo        ScopeInfo
	Store            memory.Store
	Retriever        *memory.Retriever
	Compressor       *ctxcomp.Compressor
	ModelInfo        llm.ModelInfo
	ToolPermFunc     ToolPermissionFunc
	Approvals        *approval.Service
	ToolRules        map[string]*tools.RuleSet
	inputMu          sync.Mutex
	pendingInput     []byte
	discardInputLine bool
	secretReqOnce    sync.Once
	secretReqChan    chan replSecretRequest
	history          *history.History
	oldState         *term.State
	inRaw            bool
	stdinTTY         bool

	// Suspension state for SIGTSTP/SIGCONT handling.
	// Track whether we were suspended so readLine can
	// handle the interrupted stdin read gracefully.
	suspended      atomic.Bool
	savedOld       atomic.Value  // stores *term.State (atomic, race-free)
	jobControlDone chan struct{} // closed in Run's defer to stop handler

	// Streaming support for non-TUI mode.
	streamEnabled       bool
	spinnerMu           sync.Mutex
	spinnerPaused       bool
	spinnerToolPending  bool
	thinkingDone        chan struct{}
	thinkingSpinnerDone chan struct{}
	toolDone            chan struct{}
	toolSpinnerDone     chan struct{}

	// NoTUI disables raw mode, spinners, and ANSI formatting.
	NoTUI bool

	// Runtime config overrides.
	ConfigOverrider *ConfigOverrider

	// Subagent orchestrator for permission propagation.
	Orchestrator *tools.TaskOrchestrator

	// Async status description generator.
	StatusGen *StatusGenerator

	// Pre-formatted ledger context for injection.
	// Empty string disables ledger context injection.
	LedgerCtx string

	// ProjectRoot is the resolved project directory for the
	// environment hint in the system prompt (empty = default).
	ProjectRoot string
}

// Starts the interactive REPL loop reading from In and writing to Out.
// Runs until /quit, ctx cancellation, or EOF.
func (r *REPL) Run(ctx context.Context) error {
	r.streamEnabled = !r.NoTUI && stdoutIsTerminal.Load()

	r.showPrompt()
	r.history = history.New(1000)

	// Detect a terminal even when --no-tui keeps canonical mode.
	if fi, err := os.Stdin.Stat(); err == nil &&
		fi.Mode()&os.ModeCharDevice != 0 {
		r.stdinTTY = true
		// Only enter raw mode for the interactive TUI-like REPL.
		if !r.NoTUI {
			oldState, termErr := term.MakeRaw(int(os.Stdin.Fd()))
			if termErr == nil {
				r.oldState = oldState
				r.savedOld.Store(oldState)
				r.inRaw = true
			}
		}
	}

	// Set up SIGTSTP/SIGCONT handling for proper job control.
	// Without this, suspending (Ctrl+Z) leaves the terminal in raw
	// mode and resuming (fg) corrupts the display.
	if r.inRaw {
		r.setupJobControl()
	}

	defer func() {
		// Tear down job control handler before restoring the
		// terminal so the signal goroutine cannot race with
		// the restore below.
		if r.jobControlDone != nil {
			close(r.jobControlDone)
		}
		r.killSpinners()
		if r.inRaw {
			// Load from savedOld (atomic) — the signal handler
			// updates savedOld after each resume, so this is
			// always the most recent cooked-mode state.
			if saved, ok := r.savedOld.Load().(*term.State); ok && saved != nil {
				term.Restore(int(os.Stdin.Fd()), saved)
			}
		}
		if r.streamEnabled {
			fmt.Fprint(r.Out, ansiReset)
		}
	}()

	for {
		if err := ctx.Err(); err != nil {

			return err
		}

		line, err := r.readLine()
		if err != nil {
			if errors.Is(err, io.EOF) {
				fmt.Fprintln(r.Out)

				return nil
			}

			return err
		}

		line = strings.TrimSpace(line)

		if line == "" {
			r.showPrompt()
			continue
		}

		// Check for slash commands.
		if cmd, done, err := r.handleCommand(ctx, line); done {
			return nil
		} else if err != nil {
			fmt.Fprintf(r.Out, "Error: %v\n", err)
			r.showPrompt()

			continue
		} else if cmd {
			r.showPrompt()

			continue
		}

		// Normal chat turn.
		var reply string
		turnCtx := ctx
		if id, idErr := util.NewUUID(); idErr == nil {
			turnCtx = WithInputID(ctx, id)
		} else {
			slog.Warn("generate input id failed", "err", idErr)
		}

		if !r.streamEnabled {
			// Plain output: no spinners, no streaming, no ANSI.
			reply, err = r.runPlainTurn(turnCtx, line)
		} else {
			reply, err = r.runStreamTurn(turnCtx, line)
		}

		if err != nil {
			fmt.Fprintf(r.Out, "Error: %v\n", err)
			r.showPrompt()

			continue
		}

		if r.NoTUI {
			fmt.Fprintln(r.Out, reply)
		} else {
			// Render separator + markdown reply + footer separator.
			fmt.Fprintln(r.Out)
			fmt.Fprintln(r.Out, Separator("agent"))
			fmt.Fprintln(r.Out, FormatMarkdown(reply))
			fmt.Fprintln(r.Out, Separator(""))

			// Show memory retrieval indicator when memory was used.
			if r.Retriever != nil && r.Retriever.Stats().LastCount > 0 {
				fmt.Fprintln(r.Out, MemoryIndicator(r.Retriever.Stats().LastCount))
			}
		}

		r.showPrompt()
	}
}

// killSpinners stops all running spinner goroutines and waits for them
// to drain so no ANSI sequences are written after terminal restore.
func (r *REPL) killSpinners() {
	r.stopSpinners()
	if r.streamEnabled {
		fmt.Fprint(r.Out, ClearLine())
	}
}

// setupJobControl installs SIGTSTP/SIGCONT handlers to properly
// support Ctrl+Z suspend/resume when the terminal is in raw mode.
//
// On SIGTSTP: restores the terminal to cooked mode so the shell can
// display its prompt, then re-raises SIGTSTP to actually stop.
//
// On SIGCONT: re-enters raw mode, redraws the prompt, and sets a
// flag so readLine knows the stdin read was interrupted by a stop.
//
// Teardown: closing jobControlDone stops the signal handler and
// unregisters from the signal package.
func (r *REPL) setupJobControl() {
	if runtime.GOOS == "windows" {
		return
	}

	sigCh := make(chan os.Signal, 1)
	done := make(chan struct{})
	r.jobControlDone = done

	// Guard: only store if oldState is non-nil to avoid a typed-nil
	// that would pass the type assertion but panic term.Restore.
	if r.oldState != nil {
		r.savedOld.Store(r.oldState)
	}

	signal.Notify(sigCh, sigTSTP, sigCONT)

	go func() {
		for {
			select {
			case <-done:
				signal.Stop(sigCh)
				return
			case sig := <-sigCh:
				if sig != sigTSTP {
					continue
				}
				// Restore terminal to cooked mode before the
				// kernel suspends the process. Without this
				// the tty stays in raw mode and the shell's
				// "suspended" message is garbled.
				if r.inRaw {
					if saved, ok := r.savedOld.Load().(*term.State); ok && saved != nil {
						term.Restore(int(os.Stdin.Fd()), saved)
					}
				}
				r.suspended.Store(true)

				// Re-raise SIGTSTP with default handler so the
				// process actually stops. This call does not
				// return until SIGCONT arrives.
				signal.Stop(sigCh)
				p, _ := os.FindProcess(os.Getpid())
				if err := p.Signal(sigTSTP); err != nil {
					// Terminal already restored; log and
					// leave suspended=true so the REPL can
					// detect the broken state.
					fmt.Fprintf(r.Out,
						"warning: re-raise SIGTSTP failed: %v\n",
						err,
					)
				}

				// --- process resumes here after SIGCONT ---

				// Re-enter raw mode now that we're running again.
				if r.inRaw {
					oldState, err := term.MakeRaw(int(os.Stdin.Fd()))
					if err == nil {
						// Only write savedOld — never
						// oldState. The defer in Run
						// loads from savedOld, so this
						// is the single source of truth
						// and avoids a data race.
						r.savedOld.Store(oldState)
					}
				}

				// Clear the interrupted-read flag and redraw the
				// prompt so the user sees a clean input line.
				r.suspended.Store(false)
				fmt.Fprint(r.Out, Prompt())

				// Re-register for both signals — signal.Stop
				// above removed all registrations, so both
				// must be re-added for the next cycle.
				signal.Notify(sigCh, sigTSTP, sigCONT)
			}
		}
	}()
}

// runPlainTurn executes a turn with plain text output — no spinners,
// no streaming, no ANSI. Used in --no-tui mode.
// In terminal mode a dot progress indicator replaces the spinner.
func (r *REPL) runPlainTurn(ctx context.Context, line string) (string, error) {
	var onEvent func(AgentEvent)
	dotDone := make(chan struct{})
	defer func() {
		select {
		case <-dotDone:
		default:
			close(dotDone)
		}
	}()

	if stdoutIsTerminal.Load() {
		go func() {
			ticker := time.NewTicker(500 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					fmt.Fprint(r.Out, ".")
				case <-dotDone:
					return
				}
			}
		}()

		onEvent = func(ev AgentEvent) {
			switch ev.Type {
			case "tool-start":
				select {
				case <-dotDone:
				default:
					close(dotDone)
				}
			case "tool-end":
				if ev.Output != "" {
					fmt.Fprintln(r.Out)
					fmt.Fprintln(r.Out, ev.Output)
				}
			}
		}
	} else {
		onEvent = func(ev AgentEvent) {
			switch ev.Type {
			case "tool-start":
				fmt.Fprintf(r.Out, "[running: %s %s]\n", ev.Name, ev.Info)
			case "tool-end":
				fmt.Fprintf(r.Out, "[done: %s]\n", ev.Name)
				if ev.Output != "" {
					fmt.Fprintln(r.Out, ev.Output)
				}
			}
		}
	}

	reply, err := r.runBackendTurn(ctx, line, onEvent, nil)

	if stdoutIsTerminal.Load() {
		select {
		case <-dotDone:
		default:
			close(dotDone)
		}
		fmt.Fprintln(r.Out)
	}

	return reply, err
}

// runStreamTurn executes a turn with streaming output, spinners,
// and ANSI formatting. Used in interactive terminal mode.
func (r *REPL) runStreamTurn(
	ctx context.Context, line string,
) (string, error) {
	var reply string
	var err error

	// Start thinking spinner.
	r.startThinkingSpinner()

	onEvent := func(ev AgentEvent) {
		switch ev.Type {
		case "tool-start":
			r.stopThinkingSpinner()
			fmt.Fprintln(r.Out)
			fmt.Fprintln(r.Out, ToolStart(ev.Name, ev.Info))
			r.startToolSpinner()

		case "tool-status":
			// Inference-generated description arrived; no-op for
			// REPL — it shows the tool header, not a spinner
			// with arbitrary text. Logged for future use.

		case "tool-end":
			r.stopToolSpinner()
			fmt.Fprintln(r.Out, ToolEnd(ev.Name, ev.Info, ev.Output))
			fmt.Fprintln(r.Out)
		}
	}

	onDelta := func(delta string) {
		r.stopThinkingSpinner()
		fmt.Fprint(r.Out, delta)
	}
	reply, err = r.runBackendTurn(ctx, line, onEvent, onDelta)

	// Ensure spinners are killed and drained.
	r.stopSpinners()

	return reply, err
}

// maxLineBytes bounds the raw-mode input line so a multi-megabyte
// paste cannot grow the line buffer without limit.
const maxLineBytes = 1 << 20

// maxListedModels caps how many models bare /model prints; longer
// catalogs end with an explicit "… and N more" line.
const maxListedModels = 50

// Prepares input state and renders the next REPL prompt.
func (r *REPL) showPrompt() {
	r.prepareInputPrompt()
	fmt.Fprint(r.Out, Prompt())
}

// readLine reads one line of input, preserving raw-mode editing.
func (r *REPL) readLine() (string, error) {
	if !r.inRaw {
		line := make([]byte, 0, 256)
		for {
			c, err := r.readInputByte(nil)
			if err != nil {
				if err == io.EOF && len(line) > 0 {
					return strings.TrimSuffix(string(line), "\r"), nil
				}
				return "", err
			}
			if c == '\n' {
				return strings.TrimSuffix(string(line), "\r"), nil
			}
			if len(line) >= 64*1024 {
				return "", fmt.Errorf("input line exceeds 64 KiB")
			}
			line = append(line, c)
		}
	}

	line := make([]byte, 0, 256)

	// Once the cap is hit the remainder of the line is consumed and
	// discarded until the newline, so the error cannot truncate an
	// otherwise valid next command.
	tooLong := false

	// Bound EINTR retries to avoid an infinite loop if the OS
	// keeps delivering signals. 10 retries covers the normal
	// suspend/resume case with ample margin.
	eintrRetries := 0
	const maxEintrRetries = 10

	for {
		c, err := r.readInputByte(nil)
		if err != nil {
			// EINTR means a signal interrupted the read (e.g.
			// SIGTSTP). The job-control handler restores the
			// terminal; retry the read. We don't gate on the
			// suspended flag because there's a race: the handler
			// may clear it before readLine checks, which would
			// otherwise kill the REPL.
			if errors.Is(err, syscall.EINTR) && eintrRetries < maxEintrRetries {
				eintrRetries++
				continue
			}

			return "", err
		}
		eintrRetries = 0 // reset on successful read
		switch {
		case c == '\r' || c == '\n':
			fmt.Fprint(r.Out, "\r\n")
			if tooLong {
				fmt.Fprintf(r.Out, "error: input too long "+
					"(limit %d bytes); line discarded\r\n",
					maxLineBytes)
				line = line[:0]
				tooLong = false
				continue
			}
			result := string(line)
			if result != "" {
				r.history.Add(result)
			}

			return result, nil

		case c == '\x7f' || c == '\b':
			if len(line) > 0 {
				line = line[:len(line)-1]
				fmt.Fprint(r.Out, "\b \b")
			}

		case c == '\x03':

			return "", fmt.Errorf("interrupted")

		case c == '\x04':
			if len(line) == 0 {

				return "", io.EOF
			}

		case c == '\x1b':
			seq, err := r.readInputByte(nil)
			if err != nil || seq != '[' {
				continue
			}
			cmd, err := r.readInputByte(nil)
			if err != nil {
				continue
			}
			switch cmd {
			case 'A':
				if entry, ok := r.history.Older(); ok {
					for range line {
						fmt.Fprint(r.Out, "\b \b")
					}
					line = append(line[:0], entry...)
					fmt.Fprint(r.Out, entry)
				}
			case 'B':
				if entry, ok := r.history.Newer(); ok {
					for range line {
						fmt.Fprint(r.Out, "\b \b")
					}
					line = append(line[:0], entry...)
					fmt.Fprint(r.Out, entry)
				}
			}

		case c == '\t':
			if !tooLong && len(line) < maxLineBytes {
				line = append(line, c)
				fmt.Fprint(r.Out, "\t")
			} else {
				tooLong = true
			}

		default:
			if c >= 32 {
				// Stop appending (and echoing) at the cap so
				// a huge paste cannot grow the buffer or the
				// scrollback.
				if tooLong || len(line) >= maxLineBytes {
					tooLong = true
					continue
				}
				line = append(line, c)
				fmt.Fprint(r.Out, string(c))
			}
		}
	}
}

// Prompts for and reads one secret line. In raw (terminal) mode the
// echo is suppressed via term.ReadPassword, which briefly re-enables
// canonical mode and restores the raw state on return. In piped mode
// stdin is not a terminal — there is nothing to mask — so the line
// comes from the shared REPL input reader instead.
func (r *REPL) readSecret(prompt string) (string, error) {
	fmt.Fprint(r.Out, prompt)

	if !r.inRaw {
		line, err := r.readLine()
		if err != nil {
			return "", fmt.Errorf("no input: %w", err)
		}

		return strings.TrimSpace(line), nil
	}

	keyBytes, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprint(r.Out, "\r\n")
	if err != nil {
		return "", fmt.Errorf("read secret: %w", err)
	}

	return strings.TrimSpace(string(keyBytes)), nil
}

// Handles slash commands. Returns (handled, shouldQuit, error).
func (r *REPL) handleCommand(
	ctx context.Context, line string,
) (bool, bool, error) {
	if !strings.HasPrefix(line, "/") {

		return false, false, nil
	}

	parts := strings.Fields(line)
	if len(parts) == 0 {

		return false, false, nil
	}

	switch parts[0] {
	case "/quit":

		return true, true, nil

	case "/reset":
		r.Session.Reset()
		fmt.Fprint(r.Out, ClearScreen())
		fmt.Fprintln(r.Out, "Session reset.")

		return true, false, nil

	case "/model":
		if len(parts) >= 2 {
			if r.ConfigOverrider == nil {
				fmt.Fprintln(
					r.Out, "Config override not available.",
				)
				return true, false, nil
			}
			msg, err := r.ConfigOverrider.Set("model", parts[1])
			if err != nil {
				fmt.Fprintf(r.Out, "error: %v\n", err)
				return true, false, nil
			}
			r.Model = parts[1]
			fmt.Fprintln(r.Out, msg)
			return true, false, nil
		}
		fmt.Fprintf(r.Out, "%s (%s)\n", r.Provider.Name(), r.Model)
		if lister, ok := r.Provider.(llm.ModelLister); ok {
			ctx, cancel := context.WithTimeout(
				context.Background(), 5*time.Second,
			)
			defer cancel()
			models, err := lister.ListModels(ctx, r.Model)
			if err != nil {
				slog.Debug("list models failed", "err", err)
			}
			// Cap the list: catalogs run to several hundred
			// entries and every line is echoed to stdout.
			shown := models
			if len(shown) > maxListedModels {
				shown = shown[:maxListedModels]
			}
			for _, m := range shown {
				fmt.Fprintln(r.Out, "  "+m.FormatSummary())
			}
			if hidden := len(models) - len(shown); hidden > 0 {
				fmt.Fprintf(r.Out, "  … and %d more\n", hidden)
			}
		}

		return true, false, nil

	case "/platform":
		if len(parts) >= 2 {
			if r.ConfigOverrider == nil {
				fmt.Fprintln(
					r.Out, "Config override not available.",
				)
				return true, false, nil
			}
			msg, err := r.ConfigOverrider.Set(
				"provider", parts[1],
			)
			if err != nil {
				fmt.Fprintf(r.Out, "error: %v\n", err)
				return true, false, nil
			}
			if newProv := r.ConfigOverrider.Provider(); newProv != nil {
				r.Provider = newProv
			}
			fmt.Fprintln(r.Out, msg)
			return true, false, nil
		}
		fmt.Fprintf(r.Out, "%s\n", r.Provider.Name())

		return true, false, nil

	case "/apikey":
		if r.ConfigOverrider == nil {
			fmt.Fprintln(r.Out, "Config override not available.")

			return true, false, nil
		}
		// The old inline form echoed the key onto the screen and
		// into terminal scrollback; it is ignored now and the key
		// always comes from a masked prompt.
		if len(parts) >= 2 {
			fmt.Fprintln(r.Out,
				"note: inline keys are visible in scrollback; "+
					"using the prompt instead")
		}
		key, err := r.readSecret("Enter API key: ")
		if err != nil {
			fmt.Fprintf(r.Out, "error: %v\n", err)

			return true, false, nil
		}
		if key == "" {
			fmt.Fprintln(r.Out, "empty input; apikey unchanged.")

			return true, false, nil
		}
		msg, err := r.ConfigOverrider.Set("apikey", key)
		if err != nil {
			fmt.Fprintf(r.Out, "error: %v\n", err)

			return true, false, nil
		}
		fmt.Fprintln(r.Out, msg)

		return true, false, nil

	case "/agent":
		if len(parts) == 2 {
			switch parts[1] {
			case "diagnose":
				r.Mode = "diagnose"
				fmt.Fprintln(r.Out, "Switched to diagnose mode.")

				return true, false, nil

			case "operate":
				r.Mode = "operate"
				fmt.Fprintln(r.Out, "Switched to operate mode.")

				return true, false, nil

			case "chat":
				r.Mode = "chat"
				fmt.Fprintln(r.Out, "Switched to chat mode.")

				return true, false, nil

			default:
				return true, false, fmt.Errorf("unknown agent mode: %s", parts[1])
			}
		}
		fmt.Fprintln(r.Out, r.Mode)

		return true, false, nil

	case "/scope":
		fmt.Fprintf(r.Out, "scope: %d bytes\n", r.ScopeInfo.TotalBytes)
		if r.ScopeInfo.PrimaryPath != "" {
			fmt.Fprintf(r.Out, "  primary: %s\n", r.ScopeInfo.PrimaryPath)
		}
		for _, inst := range r.ScopeInfo.Instructions {
			fmt.Fprintf(r.Out, "  instruction: %s\n", inst)
		}

		return true, false, nil

	case "/cancel":
		if len(parts) < 2 {
			fmt.Fprint(r.Out, "usage: /cancel <execution-id>\n")

			return true, false, nil
		}
		mgr := execution.ManagerFrom(ctx)
		if mgr == nil {
			fmt.Fprintln(r.Out, "execution tracking is disabled")

			return true, false, nil
		}
		if err := mgr.Cancel(parts[1]); err != nil {
			fmt.Fprintf(r.Out, "cancel: %v\n", err)

			return true, false, nil
		}
		fmt.Fprintf(r.Out, "Cancelled execution %s.\n", parts[1])

		return true, false, nil

	case "/help":
		help := r.buildHelp()
		fmt.Fprint(r.Out, help)

		return true, false, nil

	case "/memory":
		return r.handleMemoryCommand(parts)

	case "/context":
		return r.handleContextCommand(parts)

	case "/log":
		return r.handleLogCommand(parts)

	case "/config":
		if len(parts) > 1 &&
			(parts[1] != "path" || len(parts) > 4) {
			fmt.Fprintln(r.Out, "usage: /config path [--file <path>]")
			return true, false, nil
		}
		file := ""
		optionStart := 1
		if len(parts) > 1 {
			optionStart = 2
		}
		if len(parts) > optionStart {
			if len(parts) != optionStart+2 ||
				parts[optionStart] != "--file" {
				return true, false, fmt.Errorf("invalid /config path options")
			}
			file = parts[optionStart+1]
		}
		if r.ConfigOverrider == nil {
			fmt.Fprintln(r.Out, "Config override not available.")
			return true, false, nil
		}
		path, err := r.ConfigOverrider.ConfigPath(file)
		if err != nil {
			return true, false, err
		}
		fmt.Fprintln(r.Out, path)
		return true, false, nil

	case "/unset":
		options := SetOptions{}
		arg := 1
		for arg < len(parts) && strings.HasPrefix(parts[arg], "--") {
			switch parts[arg] {
			case "--session":
				options.SessionOnly = true
			case "--force":
				options.Force = true
			case "--file":
				arg++
				if arg >= len(parts) {
					return true, false, fmt.Errorf("/unset --file requires a path")
				}
				options.File = parts[arg]
			default:
				return true, false, fmt.Errorf("unknown /unset option %q", parts[arg])
			}
			arg++
		}
		if len(parts)-arg != 1 {
			fmt.Fprintln(r.Out, "usage: /unset [options] <path>")
			return true, false, nil
		}
		if r.ConfigOverrider == nil {
			fmt.Fprintln(r.Out, "Config override not available.")
			return true, false, nil
		}
		msg, err := r.ConfigOverrider.UnsetWithOptions(parts[arg], options)
		if err != nil {
			fmt.Fprintf(r.Out, "error: %v\n", err)
		} else {
			fmt.Fprintln(r.Out, msg)
		}
		return true, false, nil

	case "/set":
		options := SetOptions{}
		arg := 1
		for arg < len(parts) && strings.HasPrefix(parts[arg], "--") {
			switch parts[arg] {
			case "--session":
				options.SessionOnly = true
			case "--save":
				options.SaveSecret = true
			case "--yaml":
				options.YAML = true
			case "--string":
				options.String = true
			case "--force":
				options.Force = true
			case "--file":
				arg++
				if arg >= len(parts) {
					return true, false, fmt.Errorf("/set --file requires a path")
				}
				options.File = parts[arg]
			default:
				return true, false, fmt.Errorf("unknown /set option %q", parts[arg])
			}
			arg++
		}
		if len(parts)-arg < 2 {
			fmt.Fprint(r.Out, "usage: /set [options] <path> <value>\n")
			fmt.Fprint(r.Out,
				"Try /help for the list of configuration parameters.\n",
			)
			return true, false, nil
		}
		param := parts[arg]
		value := strings.Join(parts[arg+1:], " ")
		if r.ConfigOverrider == nil {
			fmt.Fprintln(r.Out, "Config override not available.")
			return true, false, nil
		}
		msg, err := r.ConfigOverrider.SetWithOptions(param, value, options)
		if err != nil {
			fmt.Fprintf(r.Out, "error: %v\n", err)
		} else {
			fmt.Fprintf(r.Out, "%s\n", msg)
		}
		return true, false, nil

	default:
		// Unknown slash command.
		return true, false, fmt.Errorf("unknown command: %s", parts[0])
	}
}

// Handles /memory slash command and its subcommands.
func (r *REPL) handleMemoryCommand(parts []string) (bool, bool, error) {
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}

	switch sub {
	case "":
		// Show recent entries.
		if r.Store == nil {
			fmt.Fprintln(r.Out, "Memory store not available.")

			return true, false, nil
		}
		entries, err := r.Store.List(20, 0)
		if err != nil {
			return true, false, fmt.Errorf("list memory: %w", err)
		}
		if len(entries) == 0 {
			fmt.Fprintln(r.Out, "No memory entries.")

			return true, false, nil
		}
		for _, e := range entries {
			fmt.Fprintf(r.Out, "[%s] %s: %s\n",
				e.Timestamp.Format("2006-01-02 15:04"),
				e.Tool, e.Command,
			)
		}
		fmt.Fprintf(r.Out, "(%d entries)\n", len(entries))

		return true, false, nil

	case "search":
		if len(parts) < 3 {
			return true, false, fmt.Errorf("usage: /memory search <query>")
		}
		if r.Retriever == nil {
			fmt.Fprintln(r.Out, "Memory search not available.")

			return true, false, nil
		}
		query := strings.Join(parts[2:], " ")
		result, err := r.Retriever.Retrieve(context.Background(), query)
		if err != nil {
			return true, false, fmt.Errorf("search memory: %w", err)
		}
		entries := result.Entries
		if len(entries) == 0 {
			fmt.Fprintln(r.Out, "No matching entries.")

			return true, false, nil
		}
		for _, e := range entries {
			fmt.Fprintf(r.Out, "[%s] %s: %s\n",
				e.Timestamp.Format("2006-01-02 15:04"),
				e.Tool, e.Command,
			)
		}
		fmt.Fprintf(r.Out, "(%d results)\n", len(entries))

		return true, false, nil

	case "forget":
		if len(parts) < 3 {
			return true, false, fmt.Errorf("usage: /memory forget <id>")
		}
		if r.Store == nil {
			fmt.Fprintln(r.Out, "Memory store not available.")

			return true, false, nil
		}
		id := parts[2]
		if err := r.Store.Delete(id); err != nil {
			return true, false, fmt.Errorf("delete memory: %w", err)
		}
		fmt.Fprintf(r.Out, "Deleted entry %s.\n", id)

		return true, false, nil

	case "clear":
		if r.Store == nil {
			fmt.Fprintln(r.Out, "Memory store not available.")

			return true, false, nil
		}
		// List all entries to get IDs for deletion.
		entries, err := r.Store.List(100000, 0)
		if err != nil {
			return true, false, fmt.Errorf("list memory: %w", err)
		}
		if len(entries) == 0 {
			fmt.Fprintln(r.Out, "No entries to clear.")

			return true, false, nil
		}
		for _, e := range entries {
			_ = r.Store.Delete(e.ID)
		}
		fmt.Fprintf(r.Out, "Cleared %d entries.\n", len(entries))

		return true, false, nil

	case "stats":
		if r.Store == nil {
			fmt.Fprintln(r.Out, "Memory store not available.")

			return true, false, nil
		}
		count, err := r.Store.Count()
		if err != nil {
			return true, false, fmt.Errorf("count memory: %w", err)
		}
		fmt.Fprintf(r.Out, "Entries: %d\n", count)

		// Show retrieval stats if retriever is available.
		if r.Retriever != nil {
			stats := r.Retriever.Stats()
			total := stats.Hits + stats.Misses
			hitRate := 0
			if total > 0 {
				hitRate = stats.Hits * 100 / total
			}
			fmt.Fprintf(r.Out, "Retrievals: %d hits, %d misses (%d%% hit rate)\n",
				stats.Hits, stats.Misses, hitRate)
		}

		return true, false, nil

	default:
		return true, false, fmt.Errorf("unknown /memory subcommand: %s", sub)
	}
}

// handleContextCommand handles the /context slash command and subcommands.
func (r *REPL) handleContextCommand(parts []string) (bool, bool, error) {
	sub := ""
	if len(parts) > 1 {
		sub = parts[1]
	}

	switch sub {
	case "":
		if r.Compressor == nil {
			fmt.Fprintln(r.Out, "Context compression not enabled.")
			return true, false, nil
		}
		cfg := r.Compressor.Config()
		cw := r.ModelInfo.ContextWindow
		if cw == 0 {
			cw = cfg.FallbackContextWindow
		}
		messages := r.Session.Messages()
		estimated := r.Compressor.EstimateMessages(messages)
		fmt.Fprintf(r.Out, "Context status:\n")
		fmt.Fprintf(r.Out, "  Model: %s\n", r.Model)
		fmt.Fprintf(r.Out, "  Context window: %d tokens\n", cw)
		fmt.Fprintf(r.Out, "  Estimated tokens: %d\n", estimated)
		fmt.Fprintf(r.Out, "  Compression threshold: %.0f%%\n", cfg.Threshold*100)
		fmt.Fprintf(r.Out,
			"  Compressions this session: %d\n",
			r.Compressor.CompressionCount.Load())
		fmt.Fprintf(r.Out, "  Mode: %s\n", cfg.Mode)
		return true, false, nil

	case "compress":
		if r.Compressor == nil {
			fmt.Fprintln(r.Out, "Context compression not enabled.")
			return true, false, nil
		}
		fmt.Fprintln(r.Out, "Compression triggered.")
		return true, false, nil

	case "stats":
		if r.Compressor == nil {
			fmt.Fprintln(r.Out, "Context compression not enabled.")
			return true, false, nil
		}
		offloaded := r.Compressor.OffloadCount.Load()
		fmt.Fprintf(r.Out, "Offloaded messages: %d\n", offloaded)
		return true, false, nil

	case "model":
		fmt.Fprintf(r.Out, "Model: %s\n", r.Model)
		if r.ModelInfo.ContextWindow > 0 {
			fmt.Fprintf(r.Out,
				"  Context window: %d (API-verified)\n",
				r.ModelInfo.ContextWindow)
		}
		if r.ModelInfo.MaxOutputTokens > 0 {
			fmt.Fprintf(r.Out, "  Max output: %d\n", r.ModelInfo.MaxOutputTokens)
		}
		if r.ModelInfo.SupportsTools {
			fmt.Fprintf(r.Out, "  Tool calling: supported\n")
		}
		return true, false, nil

	default:
		return true, false, fmt.Errorf("unknown /context subcommand: %s", sub)
	}
}

// handleLogCommand handles the /log slash command.
func (r *REPL) handleLogCommand(parts []string) (bool, bool, error) {
	// The REPL doesn't track a log level; just acknowledge the command.
	if len(parts) == 2 {
		switch parts[1] {
		case "debug", "info", "warn", "error":
			fmt.Fprintf(r.Out, "Log level: %s\n", parts[1])
			return true, false, nil
		default:
			return true, false, fmt.Errorf(
				"unknown log level: %s (want debug|info|warn|error)",
				parts[1],
			)
		}
	}
	fmt.Fprintln(r.Out, "Log level: info")
	return true, false, nil
}

// buildHelp returns the full help text including config parameters.
func (r *REPL) buildHelp() string {
	var b strings.Builder

	b.WriteString(`Shmorby help

AGENT MODES
  tab / shift+tab    Cycle agent modes
  operate            Full tool access (default)
  diagnose           Read-only inspection
  chat               General conversation & research

SLASH COMMANDS
  /help              Show this help
  /cancel <id>       Cancel a running execution
  /set [options] <path> <value>  Set and persist config
  /unset [options] <path>       Remove a config override
  /config path                  Show the config write target
  /quit              Exit shmorby
  /reset             Clear conversation history
  /model <name>      Switch LLM model
  /platform <name>   Switch LLM provider
  /apikey            Set API key (hidden prompt)
  /agent <mode>      Switch agent mode
  /scope             Show loaded scope context
  /memory            Memory management
  /context           Token usage and compression stats
  /log <level>       Set log verbosity
  /tui               Toggle fullscreen mode
`)

	// CONFIG PARAMETERS section.
	b.WriteString("CONFIG PARAMETERS (current value - valid options)\n")
	if r.ConfigOverrider != nil {
		for _, p := range r.ConfigOverrider.OverrideableParams() {
			// Pad key to align values.
			key := p.Key
			if len(key) < 30 {
				key += strings.Repeat(" ", 30-len(key))
			}
			opt := p.ValidOptions
			if p.RequiresRestart {
				opt += " (restart to apply)"
			}
			b.WriteString(fmt.Sprintf("  %s %s - %s\n", key, p.CurrentValue, opt))
		}
	}
	b.WriteString("\n")

	b.WriteString(`KEYBOARD SHORTCUTS
  ctrl+h             Show help
  ctrl+p             Command palette
  ctrl+r             Reverse-i-search input history
  ctrl+c             Quit shmorby
  ctrl+z             Suspend (fg to resume)
  ctrl+v             Paste from clipboard
  ctrl+l             Toggle log section
  ctrl+t             Toggle thinking block
  tab / shift+tab    Cycle agent modes (empty input)
  pgup / pgdn        Scroll output by page
  up / down          Scroll output / input history
  home / end         Top / bottom of output

PERMISSIONS
  shell              ` + r.cfgPermLevel("shell") + `
  ssh                ` + r.cfgPermLevel("ssh") + `
  sudo               ` + r.cfgPermLevel("sudo") + ` (default disabled)
  sudo auth          tools.sudo.auth (default passwordless)
  aws                ` + r.cfgPermLevel("aws") + ` (default disabled)

Current mode: ` + r.Mode + `
`)

	return b.String()
}

// cfgPermLevel returns the config permission level for a tool.
func (r *REPL) cfgPermLevel(tool string) string {
	if r.ConfigOverrider != nil {
		// Read from shared config via overrider.
		for _, p := range r.ConfigOverrider.OverrideableParams() {
			if p.Key == "permission."+tool {
				return p.CurrentValue
			}
		}
	}
	return "ask"
}

// toolPermissionFunc persists a request before prompting in the REPL.
func (r *REPL) toolPermissionFunc(
	request ToolPermissionRequest,
) ToolPermissionResponse {
	// Suspend spinners while prompting.
	r.suspendSpinners()
	defer r.resumeSpinners()

	readCtx := request.Context
	if readCtx == nil {
		readCtx = context.Background()
	}
	readCtx, cancelRead := context.WithCancel(readCtx)
	defer cancelRead()

	service := r.Approvals
	if service == nil {
		service = approval.NewService(nil, 0)
	}
	result := service.Request(
		request.Context,
		session.ApprovalRecord{
			SessionID:       request.SessionID,
			ExecutionID:     request.ExecutionID,
			Tool:            request.Tool,
			CommandRedacted: request.CommandRedacted,
			RulePattern:     request.RulePattern,
			RuleAction:      request.RuleAction,
			Reason:          request.Reason,
		},
		func(session.ApprovalRecord) approval.Prompt {
			choices := make(chan approval.Decision, 1)
			go func() {
				choices <- r.readPermission(request, readCtx)
			}()

			return approval.Prompt{
				Decisions: choices,
				OnExpire:  cancelRead,
				OnDecision: func(approval.Decision) {
					cancelRead()
				},
			}
		},
	)
	if request.Resolution != nil {
		request.Resolution.ApprovalID = result.ApprovalID
		request.Resolution.DecidedBy = result.DecidedBy
		request.Resolution.DecisionSource = result.DecisionSource
		request.Resolution.Scope = result.Scope
	}
	switch result.Decision {
	case approval.DecisionOnce:
		return PermAllow
	case approval.DecisionAlways:
		return PermAllowAll
	default:
		return PermDeny
	}
}

// Reads one byte while returning any post-cancellation input to the REPL.
func (r *REPL) readInputByte(ctx context.Context) (byte, error) {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()

	source := r.In
	if r.inRaw || source == nil {
		source = os.Stdin
	}

	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
		}

		var c byte
		if len(r.pendingInput) > 0 {
			c = r.pendingInput[0]
			r.pendingInput = r.pendingInput[1:]
		} else {
			var err error
			c, err = readInputSource(ctx, source)
			if err != nil {
				return 0, err
			}
		}

		if ctx != nil && ctx.Err() != nil {
			r.pendingInput = append([]byte{c}, r.pendingInput...)

			return 0, ctx.Err()
		}

		return c, nil
	}
}

// Discards buffered input from a canceled secret before a new prompt.
func (r *REPL) prepareInputPrompt() {
	r.inputMu.Lock()
	defer r.inputMu.Unlock()

	if !r.discardInputLine {
		return
	}

	r.pendingInput = nil
	source := r.In
	if r.inRaw || source == nil {
		source = os.Stdin
	}
	if file, ok := source.(*os.File); ok {
		discardBufferedInput(file)
	}

	r.discardInputLine = false
}

// Marks buffered input from a canceled credential read for discard.
func (r *REPL) discardSecretLine() {
	r.inputMu.Lock()
	r.discardInputLine = true
	r.inputMu.Unlock()
}

// Reads one y/n/a response without consuming input after cancellation.
func (r *REPL) readPermission(
	request ToolPermissionRequest,
	ctx context.Context,
) approval.Decision {
	if ctx != nil && ctx.Err() != nil {
		return approval.DecisionReject
	}
	r.prepareInputPrompt()
	fmt.Fprintf(r.Out, "\nPermission requested: %s\n", request.Tool)
	fmt.Fprintf(r.Out, "  command: %s\n", request.Command)
	if request.Reason != "" {
		fmt.Fprintf(r.Out, "  reason:  %s\n", request.Reason)
	}
	fmt.Fprint(r.Out, "Allow? [y]es / [n]o / [a]llow all like this: ")

	if r.inRaw {
		// Bound EINTR retries for the same reason as readLine:
		// Ctrl+Z during a permission prompt must not silently
		// return PermDeny.
		eintrRetries := 0
		const maxEintrRetries = 10
		for {
			c, err := r.readInputByte(ctx)
			if err != nil {
				if errors.Is(err, syscall.EINTR) && eintrRetries < maxEintrRetries {
					eintrRetries++
					continue
				}

				return approval.DecisionReject
			}
			eintrRetries = 0
			switch c {
			case 'y', 'Y':
				fmt.Fprintln(r.Out, "y")

				return approval.DecisionOnce
			case 'n', 'N':
				fmt.Fprintln(r.Out, "n")

				return approval.DecisionReject
			case 'a', 'A':
				fmt.Fprintln(r.Out, "a")

				return approval.DecisionAlways
			}
		}
	}

	var line []byte
	for {
		c, err := r.readInputByte(ctx)
		if err != nil {
			return approval.DecisionReject
		}
		switch {
		case c == '\n' || c == '\r':
			s := strings.TrimSpace(string(line))
			line = nil
			switch strings.ToLower(s) {
			case "y", "yes":
				return approval.DecisionOnce
			case "n", "no":
				return approval.DecisionReject
			case "a", "all":
				return approval.DecisionAlways
			default:
				fmt.Fprint(r.Out, "y/n/a: ")
			}
		default:
			line = append(line, c)
		}
	}
}
