package tools

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"shmorby/internal/audit"
	cmdexec "shmorby/internal/exec"
)

//go:embed sudo.txt
var sudoDescription string

var sudoParams = json.RawMessage(`{
	"type": "object",
	"properties": {
		"command": {
			"type": "string",
			"description": "command to execute with sudo"
		},
		"timeout_seconds": {
			"type": "integer",
			"description": "timeout in seconds (default: 120)"
		}
	},
	"required": ["command"]
}`)

type sudoArgs struct {
	Command        string `json:"command"`
	TimeoutSeconds int    `json:"timeout_seconds,omitempty"`
}

// SudoTool implements Tool for sudo command execution with
// operator-configured authentication. The zero-value auth mode is
// passwordless and keeps the existing sudo -n argv.
type SudoTool struct {
	ExecTool

	authMu sync.Mutex
	auth   SudoAuth

	failMu      sync.Mutex
	failures    int
	lastFailure time.Time

	gateOnce sync.Once
	authGate chan struct{}
}

// Creates a SudoTool with the given permission level and executor.
// Pass nil executor to use the real OS executor.
func NewSudoTool(permLevel string, executor cmdexec.Executor) *SudoTool {
	if executor == nil {
		executor = cmdexec.OSExecutor{}
	}

	return &SudoTool{
		ExecTool: ExecTool{
			perm:           permLevel,
			executor:       executor,
			defaultTimeout: 120,
		},
	}
}

// Returns the tool name.
func (s *SudoTool) Name() string { return "sudo" }

// Returns the embedded LLM description.
func (s *SudoTool) Description() string { return sudoDescription }

// Returns the JSON schema for sudo parameters.
func (s *SudoTool) Parameters() json.RawMessage { return sudoParams }

// PermLevel returns the configured permission level.
func (s *SudoTool) PermLevel() string { return s.perm }

// SetPerm updates the permission level at runtime.
func (s *SudoTool) SetPerm(level string) { s.perm = level }

// Parses args, runs the command with the configured auth mode and
// timeout, truncates output, and redacts secrets. Permission is
// enforced by the agent loop.
func (s *SudoTool) Run(
	ctx context.Context, args json.RawMessage,
) (string, error) {
	var a sudoArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return "", fmt.Errorf("invalid sudo args: %w", err)
	}
	if a.Command == "" {
		return "", fmt.Errorf(
			`sudo: missing required field "command"`,
		)
	}

	timeout := s.defaultTimeout
	if a.TimeoutSeconds > 0 {
		timeout = a.TimeoutSeconds
	}
	// Clamp to hard ceiling to prevent resource exhaustion.
	if timeout > maxTimeoutSeconds {
		timeout = maxTimeoutSeconds
	}

	cmdCtx, cancel := context.WithTimeout(ctx,
		time.Duration(timeout)*time.Second,
	)
	defer cancel()

	start := time.Now()
	mode := normalizeSudoAuth(s.sudoAuth().Mode)

	var out []byte
	var err error
	var prompted bool
	if mode == SudoAuthPasswordless {
		out, err = s.runPasswordless(cmdCtx, a.Command)
	} else {
		out, prompted, err = s.runWithAuth(
			cmdCtx, a.Command, mode,
		)
	}
	elapsed := time.Since(start)

	slog.Info("tool run",
		"tool", ToolSudo,
		"duration_ms", elapsed.Milliseconds(),
		"exit", formatExitStatus(err),
		"args", string(RedactArgs(args)),
		"sudo_auth", mode,
		"sudo_prompted", prompted,
	)

	auditErr := logAuditEvent(
		s.auditLogger, ctx, ToolSudo, args, elapsed, err, out,
		&audit.OutputCapture{
			SessionID:  SessionIDFrom(ctx),
			Stdout:     string(out),
			StdoutSize: len(out),
			Checksum:   audit.ComputeChecksum(string(out)),
		},
	)

	result := string(TruncateOutput(out))

	var runErr error
	if err != nil {
		result, runErr = exitCodeResult(result, err, elapsed, ToolSudo)
	}

	if auditErr != nil {
		auditErr = fmt.Errorf("sudo audit: %w", auditErr)
	}

	return result, joinAuditErr(runErr, auditErr)
}
