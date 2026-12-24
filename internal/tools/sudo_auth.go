package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	cmdexec "shmorby/internal/exec"
	"shmorby/internal/redact"
	"shmorby/internal/secret"
	"shmorby/internal/util"
)

// Sudo authentication modes.
const (
	SudoAuthPasswordless = "passwordless"
	SudoAuthPrompt       = "prompt"
	SudoAuthFile         = "file"
	SudoAuthAskpass      = "askpass"
)

const (
	// sudoMaxFailures is the number of consecutive rejected
	// passwords that triggers the backoff window.
	sudoMaxFailures = 3
	// sudoBackoff is how long further attempts are refused after
	// too many consecutive failures.
	sudoBackoff = 60 * time.Second
)

// SudoAuth holds operator-configured sudo authentication settings.
// The zero value means passwordless.
type SudoAuth struct {
	Mode         string
	PasswordFile string
	Askpass      string
}

// sudoNow is injectable so backoff tests are deterministic.
var sudoNow = time.Now

// sudoPromptSeq correlates prompts without persisting them.
var sudoPromptSeq atomic.Uint64

// sudoCredential is a single-use credential. Askpass mode holds only
// the validated helper path; the password never enters this process.
type sudoCredential struct {
	value   []byte
	askpass string
}

// Zeroes the credential value.
func (c *sudoCredential) zero() {
	if c == nil {
		return
	}
	secret.Zero(c.value)
	c.value = nil
}

// SetSudoAuth updates the authentication settings.
func (s *SudoTool) SetSudoAuth(a SudoAuth) {
	a.Mode = normalizeSudoAuth(a.Mode)
	s.authMu.Lock()
	s.auth = a
	s.authMu.Unlock()
}

// Returns a copy of the configured auth settings.
func (s *SudoTool) sudoAuth() SudoAuth {
	s.authMu.Lock()
	defer s.authMu.Unlock()

	return s.auth
}

// Normalizes an auth mode value.
func normalizeSudoAuth(mode string) string {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		return SudoAuthPasswordless
	}

	return mode
}

// Runs a passwordless command. Executors without RunOpts keep the
// original sudo -n call; otherwise the probe detects password needs
// and the requested command resolves command-specific access.
func (s *SudoTool) runPasswordless(
	ctx context.Context, command string,
) ([]byte, error) {
	oe, ok := s.executor.(cmdexec.OptionsExecutor)
	if !ok {
		return s.runReal(ctx, command)
	}

	out, kind, err := s.probeSudo(ctx, oe)
	if kind != secret.FailureNone && kind != secret.FailureDenied {
		return out, err
	}

	return s.runReal(ctx, command)
}

// Runs the command using the configured auth mode. Passwordless mode
// keeps the exact existing argv and executor call. Returns whether an
// interactive prompt was presented for logging.
func (s *SudoTool) runWithAuth(
	ctx context.Context, command, mode string,
) ([]byte, bool, error) {
	oe, ok := s.executor.(cmdexec.OptionsExecutor)
	if !ok {
		return nil, false, fmt.Errorf(
			"sudo: authentication mode %q requires an executor "+
				"with stdin/env support", mode,
		)
	}

	probeOut, kind, probeErr := s.probeSudo(ctx, oe)
	// The probe tests `true`, which command-specific rules can deny.
	switch kind {
	case secret.FailureNone, secret.FailureDenied:
		if kind == secret.FailureNone {
			s.resetFailures()
		}
		out, err := s.runReal(ctx, command)
		if err == nil {
			if kind == secret.FailureDenied {
				s.resetFailures()
			}

			return out, false, nil
		}
		if secret.ClassifySudoFailure(out, err) !=
			secret.FailureNeedsPassword {
			return out, false, err
		}
	case secret.FailureNeedsPassword:
	default:
		return probeOut, false, probeErr
	}

	cred, prompted, valOut, err := s.authenticate(
		ctx, oe, command, mode,
	)
	if err != nil {
		return valOut, prompted, err
	}
	defer cred.zero()

	var out []byte
	postOut, postKind, postErr := s.probeSudo(ctx, oe)
	if postKind == secret.FailureNeedsPassword {
		// One fallback for a timestamp policy or expiry race.
		out, err = s.runDirect(ctx, oe, command, mode, cred)
	} else if postKind == secret.FailureNone ||
		postKind == secret.FailureDenied {
		// A denial of `true` does not imply this command is denied.
		// Keep the caller locale for the real command. The adjacent
		// sudo probe classifies timestamp failures under LC_ALL=C.
		out, err = s.runReal(ctx, command)
		if err != nil && secret.ClassifySudoFailure(out, err) ==
			secret.FailureNeedsPassword {
			// One fallback for a timestamp expiry race. Never loop.
			out, err = s.runDirect(ctx, oe, command, mode, cred)
		}
	} else {
		return postOut, prompted, postErr
	}
	if err != nil {
		if secret.ClassifySudoFailure(out, err) ==
			secret.FailureAuthFailed {
			s.noteAuthFailure()
		}

		return out, prompted, err
	}

	s.resetFailures()

	return out, prompted, nil
}

// Probes `sudo -n true` with a stable locale and no askpass.
func (s *SudoTool) probeSudo(
	ctx context.Context, oe cmdexec.OptionsExecutor,
) ([]byte, secret.FailureKind, error) {
	out, err := oe.RunWith(ctx, cmdexec.RunOpts{
		Env:   []string{"LC_ALL=C"},
		Unset: []string{"SUDO_ASKPASS", "SUDO_ASKPASS_REQUIRE"},
	}, "sudo", "-n", "true")

	return out, secret.ClassifySudoFailure(out, err), err
}

// Serializes credential acquisition, enforces backoff, obtains the
// credential, updates sudo's timestamp, and returns the credential.
// Validation output is returned on failure so the caller can surface
// the real sudo error without the credential.
func (s *SudoTool) authenticate(
	ctx context.Context,
	oe cmdexec.OptionsExecutor,
	command, mode string,
) (*sudoCredential, bool, []byte, error) {
	if err := s.acquireGate(ctx); err != nil {
		return nil, false, nil, err
	}
	defer s.releaseGate()

	if err := s.checkBackoff(); err != nil {
		return nil, false, nil, err
	}

	cred, prompted, err := s.sourcePassword(ctx, command, mode)
	if err != nil {
		return nil, prompted, nil, err
	}

	out, err := s.validateSudo(ctx, oe, mode, cred)
	if err != nil {
		cred.zero()
		kind := secret.ClassifySudoFailure(out, err)
		if kind == secret.FailureAuthFailed {
			s.noteAuthFailure()

			return nil, prompted, out, errors.New(
				"sudo: authentication failed (password rejected)",
			)
		}
		if contextErr := ctx.Err(); contextErr != nil {
			return nil, prompted, out, fmt.Errorf(
				"sudo: authentication: %w", contextErr,
			)
		}
		if kind == secret.FailureNeedsPassword {
			return nil, prompted, out, errors.New(
				"sudo: authentication failed (password rejected)",
			)
		}

		return nil, prompted, out, fmt.Errorf(
			"sudo: authentication failed: %s",
			boundedSnippet(out),
		)
	}

	s.resetFailures()

	return cred, prompted, nil, nil
}

// Obtains a credential from the configured source.
func (s *SudoTool) sourcePassword(
	ctx context.Context, command, mode string,
) (*sudoCredential, bool, error) {
	switch mode {
	case SudoAuthPrompt:

		return s.promptPassword(ctx, command)
	case SudoAuthFile:
		auth := s.sudoAuth()
		if auth.PasswordFile == "" {
			return nil, false, errors.New(
				"sudo: password_file is required for auth: file",
			)
		}
		path := util.ExpandPath(auth.PasswordFile)
		val, err := secret.ReadPasswordFile(path)
		if err != nil {
			return nil, false, fmt.Errorf("sudo: %w", err)
		}

		return &sudoCredential{value: val}, false, nil
	case SudoAuthAskpass:
		auth := s.sudoAuth()
		path, err := secret.ValidateAskpass(auth.Askpass)
		if err != nil {
			return nil, false, fmt.Errorf("sudo: %w", err)
		}

		return &sudoCredential{askpass: path}, false, nil
	default:

		return nil, false, fmt.Errorf(
			"sudo: invalid auth mode %q", mode,
		)
	}
}

// Asks the active frontend for a password.
func (s *SudoTool) promptPassword(
	ctx context.Context, command string,
) (*sudoCredential, bool, error) {
	if secret.HandlerFrom(ctx) == nil {
		return nil, false, errors.New(
			"sudo: password required but no interactive prompt " +
				"available; use tools.sudo.auth: file or askpass",
		)
	}

	id := fmt.Sprintf(
		"sudo-%d", sudoPromptSeq.Add(1),
	)
	val, err := secret.Request(ctx, secret.Prompt{
		ID:      id,
		Kind:    "sudo_password",
		Tool:    ToolSudo,
		Command: redact.SecretString(command),
		Prompt:  "sudo password: ",
	})
	if err != nil {
		if errors.Is(err, secret.ErrUnavailable) {
			return nil, false, errors.New(
				"sudo: password required but no interactive " +
					"prompt available; use tools.sudo.auth: " +
					"file or askpass",
			)
		}
		if errors.Is(err, secret.ErrCanceled) {
			return nil, true, fmt.Errorf(
				"sudo: password prompt canceled: %w",
				secret.ErrCanceled,
			)
		}
		return nil, true, fmt.Errorf(
			"sudo: password prompt: %w", err,
		)
	}

	return &sudoCredential{value: val}, true, nil
}

// Validates the credential with sudo -v and updates the timestamp.
func (s *SudoTool) validateSudo(
	ctx context.Context,
	oe cmdexec.OptionsExecutor,
	mode string,
	cred *sudoCredential,
) ([]byte, error) {
	opts := cmdexec.RunOpts{Env: []string{"LC_ALL=C"}}
	args := []string{"-S", "-p", "", "-v"}
	if mode == SudoAuthAskpass {
		args = []string{"-A", "-p", "", "-v"}
		opts.Env = append(opts.Env, "SUDO_ASKPASS="+cred.askpass)
	} else {
		stdin := credentialInput(cred.value)
		defer secret.Zero(stdin)
		opts.Stdin = stdin
	}

	return oe.RunWith(ctx, opts, "sudo", args...)
}

// Runs the real command with sudo -n, preserving existing behavior.
func (s *SudoTool) runReal(
	ctx context.Context, command string,
) ([]byte, error) {
	return s.executor.Run(
		ctx, "sudo", "-n", "sh", "-c", command,
	)
}

// Runs the real command directly with the credential. Used once when
// a post-validation probe reports that a password is still needed.
func (s *SudoTool) runDirect(
	ctx context.Context,
	oe cmdexec.OptionsExecutor,
	command, mode string,
	cred *sudoCredential,
) ([]byte, error) {
	opts := cmdexec.RunOpts{Env: []string{"LC_ALL=C"}}
	args := []string{"-S", "-p", "", "--", "sh", "-c", command}
	if mode == SudoAuthAskpass {
		args = []string{"-A", "-p", "", "--", "sh", "-c", command}
		opts.Env = append(
			opts.Env, "SUDO_ASKPASS="+cred.askpass,
		)
	} else {
		stdin := credentialInput(cred.value)
		defer secret.Zero(stdin)
		opts.Stdin = stdin
	}

	return oe.RunWith(ctx, opts, "sudo", args...)
}

// Returns a credential line for sudo -S. The caller zeroes the copy.
func credentialInput(val []byte) []byte {
	out := make([]byte, len(val)+1)
	copy(out, val)
	out[len(val)] = '\n'

	return out
}

// Truncates sudo output for an error string without exposing a
// credential.
func boundedSnippet(out []byte) string {
	text := strings.Join(strings.Fields(string(out)), " ")
	if text == "" {
		return "sudo exited unsuccessfully"
	}
	if len(text) > 200 {
		text = text[:200] + "…"
	}

	return text
}

// Acquires the serialized credential gate or honors ctx.
func (s *SudoTool) acquireGate(ctx context.Context) error {
	gate := s.gate()
	select {
	case gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf(
			"sudo: waiting for credential prompt: %w", ctx.Err(),
		)
	}
}

// Releases the credential gate.
func (s *SudoTool) releaseGate() {
	<-s.gate()
}

// Returns the lazily initialized gate channel.
func (s *SudoTool) gate() chan struct{} {
	s.gateOnce.Do(func() {
		s.authGate = make(chan struct{}, 1)
	})

	return s.authGate
}

// Refuses attempts during the backoff window.
func (s *SudoTool) checkBackoff() error {
	s.failMu.Lock()
	defer s.failMu.Unlock()

	if s.failures < sudoMaxFailures {
		return nil
	}
	elapsed := sudoNow().Sub(s.lastFailure)
	if elapsed >= sudoBackoff {
		s.failures = 0
		s.lastFailure = time.Time{}

		return nil
	}
	remaining := sudoBackoff - elapsed
	secs := int((remaining + time.Second - 1) / time.Second)

	return fmt.Errorf(
		"sudo: too many authentication failures; retry in %ds",
		secs,
	)
}

// Records one consecutive authentication failure.
func (s *SudoTool) noteAuthFailure() {
	s.failMu.Lock()
	defer s.failMu.Unlock()

	s.failures++
	s.lastFailure = sudoNow()
}

// Clears the consecutive failure counter.
func (s *SudoTool) resetFailures() {
	s.failMu.Lock()
	defer s.failMu.Unlock()

	s.failures = 0
	s.lastFailure = time.Time{}
}
