package tools

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	cmdexec "shmorby/internal/exec"
	"shmorby/internal/secret"
)

// sudoCall records one fake executor invocation.
type sudoCall struct {
	Name string
	Args []string
	Opts cmdexec.RunOpts
}

// fakeSudo simulates a sudo binary with a timestamp cache.
type fakeSudo struct {
	mu       sync.Mutex
	password string
	authed   bool
	calls    []sudoCall
	// forceDirect makes the real sudo -n fail with needs-password
	// after validation, exercising the one-shot fallback.
	forceDirect bool
	handle      func(
		args []string, opts cmdexec.RunOpts,
	) ([]byte, error)
}

// Run implements the base Executor interface.
func (f *fakeSudo) Run(
	ctx context.Context, name string, args ...string,
) ([]byte, error) {
	return f.RunWith(ctx, cmdexec.RunOpts{}, name, args...)
}

// RunWith records the call and returns simulated sudo behavior.
func (f *fakeSudo) RunWith(
	_ context.Context, opts cmdexec.RunOpts, name string,
	args ...string,
) ([]byte, error) {
	f.mu.Lock()
	recorded := opts
	if opts.Stdin != nil {
		recorded.Stdin = append([]byte{}, opts.Stdin...)
	}
	f.calls = append(f.calls, sudoCall{
		Name: name,
		Args: append([]string{}, args...),
		Opts: recorded,
	})
	f.mu.Unlock()

	if f.handle != nil {
		return f.handle(args, opts)
	}

	switch {
	case isProbe(args):
		f.mu.Lock()
		authed := f.authed
		f.mu.Unlock()
		if authed && !f.forceDirect {
			return nil, nil
		}

		return []byte("sudo: a password is required"),
			errors.New("exit status 1")
	case isValidate(args, "-S"):
		if string(opts.Stdin) == f.password+"\n" {
			f.mu.Lock()
			f.authed = true
			f.mu.Unlock()

			return nil, nil
		}

		return []byte("Sorry, try again."),
			errors.New("exit status 1")
	case isValidate(args, "-A"):
		if hasEnv(opts.Env, "SUDO_ASKPASS="+f.password) {
			f.mu.Lock()
			f.authed = true
			f.mu.Unlock()

			return nil, nil
		}

		return []byte("Sorry, try again."),
			errors.New("exit status 1")
	case isReal(args):
		f.mu.Lock()
		authed := f.authed && !f.forceDirect
		f.mu.Unlock()
		if authed {
			return []byte("ok"), nil
		}

		return []byte("sudo: a password is required"),
			errors.New("exit status 1")
	case isDirect(args, "-S"):
		if string(opts.Stdin) == f.password+"\n" {
			return []byte("fallback ok"), nil
		}

		return []byte("Sorry, try again."),
			errors.New("exit status 1")
	case isDirect(args, "-A"):
		if hasEnv(opts.Env, "SUDO_ASKPASS="+f.password) {
			return []byte("fallback ok"), nil
		}

		return []byte("Sorry, try again."),
			errors.New("exit status 1")
	}

	return nil, fmt.Errorf("unexpected sudo call: %v", args)
}

// Returns recorded calls.
func (f *fakeSudo) recorded() []sudoCall {
	f.mu.Lock()
	defer f.mu.Unlock()

	return append([]sudoCall{}, f.calls...)
}

// isProbe reports a `sudo -n true` call.
func isProbe(args []string) bool {
	return len(args) == 2 && args[0] == "-n" && args[1] == "true"
}

// isValidate reports a `sudo -S|-A -p "" -v` call.
func isValidate(args []string, flag string) bool {
	return len(args) == 4 && args[0] == flag &&
		args[1] == "-p" && args[2] == "" && args[3] == "-v"
}

// isReal reports a `sudo -n sh -c command` call.
func isReal(args []string) bool {
	return len(args) == 4 && args[0] == "-n" &&
		args[1] == "sh" && args[2] == "-c"
}

// isDirect reports a `sudo -S|-A -p "" -- sh -c command` call.
func isDirect(args []string, flag string) bool {
	return len(args) == 7 && args[0] == flag &&
		args[1] == "-p" && args[2] == "" &&
		args[3] == "--" && args[4] == "sh" &&
		args[5] == "-c"
}

// hasEnv reports whether env contains target.
func hasEnv(env []string, target string) bool {
	for _, entry := range env {
		if entry == target {
			return true
		}
	}

	return false
}

// passwordHandler returns a handler that answers with pw.
func passwordHandler(pw string, calls *int) secret.Handler {
	return func(
		_ context.Context, _ secret.Prompt,
	) (secret.Response, error) {
		if calls != nil {
			(*calls)++
		}

		return secret.Response{Value: []byte(pw)}, nil
	}
}

// TestSudoTool_PromptMode_AsksHandlerAndUsesStdin checks the prompt
// path validates once and runs the real command with sudo -n.
func TestSudoTool_PromptMode_AsksHandlerAndUsesStdin(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	prompts := 0
	ctx := secret.WithHandler(
		context.Background(), passwordHandler("hunter2", &prompts),
	)
	out, err := tool.Run(
		ctx, []byte(`{"command":"systemctl status nginx"}`),
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "ok" {
		t.Errorf("want ok, got %q", out)
	}
	if prompts != 1 {
		t.Errorf("want 1 prompt, got %d", prompts)
	}

	calls := fake.recorded()
	if len(calls) != 4 {
		t.Fatalf("want 4 calls, got %d: %+v", len(calls), calls)
	}
	if !isProbe(calls[0].Args) {
		t.Errorf("first call not probe: %v", calls[0].Args)
	}
	if !isValidate(calls[1].Args, "-S") {
		t.Errorf("second call not validation: %v", calls[1].Args)
	}
	if string(calls[1].Opts.Stdin) != "hunter2\n" {
		t.Errorf("validation stdin = %q", calls[1].Opts.Stdin)
	}
	if !isProbe(calls[2].Args) {
		t.Errorf("third call not post-validation probe: %v", calls[2].Args)
	}
	if !isReal(calls[3].Args) {
		t.Errorf("fourth call not real: %v", calls[3].Args)
	}
	for i := 0; i < 3; i++ {
		if !hasEnv(calls[i].Opts.Env, "LC_ALL=C") {
			t.Errorf("sudo probe/validation %d missing LC_ALL=C", i)
		}
	}
	if len(calls[3].Opts.Env) != 0 {
		t.Errorf("real command locale was overridden: %v",
			calls[3].Opts.Env)
	}
	if strings.Contains(out, "hunter2") {
		t.Error("password leaked into result")
	}
}

// TestSudoTool_PromptMode_CommandRedacted checks the credential prompt
// receives a redacted command string.
func TestSudoTool_PromptMode_CommandRedacted(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	var got string
	ctx := secret.WithHandler(context.Background(), func(
		_ context.Context, p secret.Prompt,
	) (secret.Response, error) {
		got = p.Command

		return secret.Response{Value: []byte("hunter2")}, nil
	})
	args := []byte(
		`{"command":"curl -H 'Authorization: Bearer ` +
			`verylongsecrettoken12345' https://example.test"}`,
	)
	if _, err := tool.Run(ctx, args); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(got, "verylongsecrettoken12345") {
		t.Errorf("prompt command contains secret: %q", got)
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Errorf("prompt command not redacted: %q", got)
	}
}

// TestSudoTool_PromptMode_CachedTimestampSkipsPrompt checks a valid
// sudo timestamp avoids any credential source access.
func TestSudoTool_PromptMode_CachedTimestampSkipsPrompt(t *testing.T) {
	fake := &fakeSudo{password: "hunter2", authed: true}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	prompts := 0
	ctx := secret.WithHandler(
		context.Background(), passwordHandler("hunter2", &prompts),
	)
	if _, err := tool.Run(ctx, []byte(`{"command":"id"}`)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if prompts != 0 {
		t.Errorf("want no prompt, got %d", prompts)
	}
	if calls := fake.recorded(); len(calls) != 2 {
		t.Errorf("want probe + real, got %d calls", len(calls))
	}
}

// TestSudoTool_PromptMode_WrongPassword_FailsOnce checks no retry.
func TestSudoTool_PromptMode_WrongPassword_FailsOnce(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	wrong := 0
	ctx := secret.WithHandler(
		context.Background(), passwordHandler("wrong", &wrong),
	)
	out, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err == nil {
		t.Fatal("want authentication error")
	}
	if !strings.Contains(out, "Sorry, try again") {
		t.Errorf("want validation output, got %q", out)
	}
	if wrong != 1 {
		t.Errorf("want exactly 1 prompt, got %d", wrong)
	}
	if !strings.Contains(err.Error(), "authentication failed") {
		t.Errorf("want authentication error, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong") {
		t.Error("password leaked into error")
	}
	if got := tool.failures; got != 1 {
		t.Errorf("failures = %d, want 1", got)
	}
}

// TestSudoTool_PromptMode_NoHandler_FailsClosed checks headless use.
func TestSudoTool_PromptMode_NoHandler_FailsClosed(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	_, err := tool.Run(context.Background(), []byte(`{"command":"id"}`))
	if err == nil {
		t.Fatal("want error without handler")
	}
	if !strings.Contains(
		err.Error(), "no interactive prompt available",
	) {
		t.Errorf("want actionable error, got %v", err)
	}
	if calls := fake.recorded(); len(calls) != 1 {
		t.Errorf("want only probe, got %d calls", len(calls))
	}
}

// TestSudoTool_PromptMode_Canceled checks user cancellation is
// distinct and does not retry.
func TestSudoTool_PromptMode_Canceled(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	ctx := secret.WithHandler(
		context.Background(), func(
			context.Context, secret.Prompt,
		) (secret.Response, error) {
			return secret.Response{Err: secret.ErrCanceled}, nil
		},
	)
	_, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err == nil || !strings.Contains(err.Error(), "canceled") {
		t.Fatalf("want canceled error, got %v", err)
	}
	if !errors.Is(err, secret.ErrCanceled) {
		t.Error("user cancel must wrap secret.ErrCanceled")
	}
	if errors.Is(err, context.Canceled) {
		t.Error("user cancel must not look like context cancellation")
	}
}

// TestSudoTool_PromptMode_Timeout checks the tool deadline is honored.
func TestSudoTool_PromptMode_Timeout(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	ctx, cancel := context.WithTimeout(
		context.Background(), 40*time.Millisecond,
	)
	defer cancel()
	ctx = secret.WithHandler(ctx, func(
		ctx context.Context, _ secret.Prompt,
	) (secret.Response, error) {
		<-ctx.Done()

		return secret.Response{}, ctx.Err()
	})

	_, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}

// TestSudoTool_FileMode_ReadsCredential checks file auth.
func TestSudoTool_FileMode_ReadsCredential(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sudo-pass")
	if err := os.WriteFile(path, []byte("hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{
		Mode: SudoAuthFile, PasswordFile: path,
	})

	if _, err := tool.Run(
		context.Background(), []byte(`{"command":"id"}`),
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	calls := fake.recorded()
	if len(calls) != 4 || !isValidate(calls[1].Args, "-S") {
		t.Fatalf("unexpected calls: %+v", calls)
	}
	if string(calls[1].Opts.Stdin) != "hunter2\n" {
		t.Errorf("stdin = %q", calls[1].Opts.Stdin)
	}
}

// TestSudoTool_FileMode_InsecureFile_Fails checks mode enforcement.
func TestSudoTool_FileMode_InsecureFile_Fails(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sudo-pass")
	if err := os.WriteFile(path, []byte("hunter2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}

	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{
		Mode: SudoAuthFile, PasswordFile: path,
	})

	_, err := tool.Run(context.Background(), []byte(`{"command":"id"}`))
	if err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("want mode error, got %v", err)
	}
	if calls := fake.recorded(); len(calls) != 1 {
		t.Errorf("want only probe, got %d calls", len(calls))
	}
}

// TestSudoTool_AskpassMode_SetsEnvForChild checks askpass mode.
func TestSudoTool_AskpassMode_SetsEnvForChild(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "askpass")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(helper, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUDO_ASKPASS", "")

	fake := &fakeSudo{password: helper}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{
		Mode: SudoAuthAskpass, Askpass: helper,
	})

	if _, err := tool.Run(
		context.Background(), []byte(`{"command":"id"}`),
	); err != nil {
		t.Fatalf("Run: %v", err)
	}
	calls := fake.recorded()
	if !isValidate(calls[1].Args, "-A") {
		t.Fatalf("want -A validation, got %v", calls[1].Args)
	}
	if !hasEnv(calls[1].Opts.Env, "SUDO_ASKPASS="+helper) {
		t.Errorf("validation env missing helper: %v",
			calls[1].Opts.Env)
	}
	if got := os.Getenv("SUDO_ASKPASS"); got != "" {
		t.Errorf("parent environment mutated: %q", got)
	}
}

// TestSudoTool_AskpassMode_RejectsWritableHelper checks permissions.
func TestSudoTool_AskpassMode_RejectsWritableHelper(t *testing.T) {
	dir := t.TempDir()
	helper := filepath.Join(dir, "askpass")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\n"), 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(helper, 0o777); err != nil {
		t.Fatal(err)
	}

	fake := &fakeSudo{password: helper}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{
		Mode: SudoAuthAskpass, Askpass: helper,
	})

	_, err := tool.Run(context.Background(), []byte(`{"command":"id"}`))
	if err == nil || !strings.Contains(err.Error(), "writable") {
		t.Fatalf("want helper permission error, got %v", err)
	}
}

// TestSudoTool_Backoff_AfterThreeFailures checks prompt storms stop.
func TestSudoTool_Backoff_AfterThreeFailures(t *testing.T) {
	now := time.Unix(1000, 0)
	oldNow := sudoNow
	sudoNow = func() time.Time { return now }
	defer func() { sudoNow = oldNow }()

	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	prompts := 0
	ctx := secret.WithHandler(
		context.Background(), passwordHandler("wrong", &prompts),
	)
	for i := 0; i < 3; i++ {
		_, err := tool.Run(ctx, []byte(`{"command":"id"}`))
		if err == nil {
			t.Fatalf("attempt %d: want error", i)
		}
		now = now.Add(time.Second)
	}
	if prompts != 3 {
		t.Fatalf("want 3 prompts, got %d", prompts)
	}

	_, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err == nil || !strings.Contains(
		err.Error(), "too many authentication failures",
	) {
		t.Fatalf("want backoff error, got %v", err)
	}
	if prompts != 3 {
		t.Errorf("backoff must not prompt, got %d", prompts)
	}

	now = now.Add(sudoBackoff)
	if _, err := tool.Run(ctx, []byte(`{"command":"id"}`)); err == nil {
		t.Fatal("want error after window from wrong password")
	}
	if prompts != 4 {
		t.Errorf("want prompt after backoff window, got %d", prompts)
	}
}

// TestSudoTool_DirectFallback_Once checks the one-shot -S fallback.
func TestSudoTool_DirectFallback_Once(t *testing.T) {
	fake := &fakeSudo{password: "hunter2", forceDirect: true}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	ctx := secret.WithHandler(
		context.Background(), passwordHandler("hunter2", nil),
	)
	out, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "fallback ok" {
		t.Errorf("want fallback output, got %q", out)
	}

	direct := 0
	for _, c := range fake.recorded() {
		if isDirect(c.Args, "-S") {
			direct++
			if !hasEnv(c.Opts.Env, "LC_ALL=C") {
				t.Errorf("direct fallback missing LC_ALL=C: %v",
					c.Opts.Env)
			}
		}
	}
	if direct != 1 {
		t.Errorf("want exactly one direct fallback, got %d", direct)
	}
}

// TestSudoTool_ProbeDenied_UsesRealCommand checks the requested command
// resolves a probe denial.
func TestSudoTool_ProbeDenied_UsesRealCommand(t *testing.T) {
	fake := &fakeSudo{}
	fake.handle = func(
		args []string, _ cmdexec.RunOpts,
	) ([]byte, error) {
		return []byte("user is not in the sudoers file"),
			errors.New("exit status 1")
	}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	prompts := 0
	ctx := secret.WithHandler(
		context.Background(), passwordHandler("hunter2", &prompts),
	)
	out, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err == nil {
		t.Fatal("want command error")
	}
	if !strings.Contains(out, "not in the sudoers file") {
		t.Errorf("want command output, got %q", out)
	}
	if prompts != 0 {
		t.Errorf(
			"fully denied command must not prompt, got %d", prompts,
		)
	}
	calls := fake.recorded()
	if len(calls) != 2 || !isProbe(calls[0].Args) ||
		!isReal(calls[1].Args) {
		t.Errorf("want probe then real command, got %+v", calls)
	}
}

// TestSudoTool_Passwordless_ProbeDenied_RunsAllowedCommand checks a
// command-specific NOPASSWD rule survives denial of the probe command.
func TestSudoTool_Passwordless_ProbeDenied_RunsAllowedCommand(
	t *testing.T,
) {
	fake := &fakeSudo{}
	fake.handle = func(
		args []string, _ cmdexec.RunOpts,
	) ([]byte, error) {
		if isProbe(args) {
			return []byte(
				"alice is not allowed to execute /usr/bin/true",
			), errors.New("exit status 1")
		}
		if isReal(args) {
			return []byte("ok"), nil
		}

		return nil, fmt.Errorf("unexpected sudo call: %v", args)
	}
	tool := NewSudoTool("allow", fake)

	out, err := tool.Run(
		context.Background(), []byte(`{"command":"id"}`),
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "ok" {
		t.Errorf("want ok, got %q", out)
	}
	calls := fake.recorded()
	if len(calls) != 2 || !isProbe(calls[0].Args) ||
		!isReal(calls[1].Args) {
		t.Errorf("want probe then real command, got %+v", calls)
	}
}

// TestSudoTool_PromptMode_RestrictedCommand authenticates when the
// permitted command needs a password but the probe command is denied.
func TestSudoTool_PromptMode_RestrictedCommand(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	fake.handle = func(
		args []string, opts cmdexec.RunOpts,
	) ([]byte, error) {
		switch {
		case isProbe(args):
			return []byte(
				"alice is not allowed to execute /usr/bin/true",
			), errors.New("exit status 1")
		case isReal(args):
			fake.mu.Lock()
			authed := fake.authed
			fake.mu.Unlock()
			if authed {
				return []byte("ok"), nil
			}

			return []byte("sudo: a password is required"),
				errors.New("exit status 1")
		case isValidate(args, "-S"):
			if string(opts.Stdin) == fake.password+"\n" {
				fake.mu.Lock()
				fake.authed = true
				fake.mu.Unlock()

				return nil, nil
			}
			return []byte("Sorry, try again."),
				errors.New("exit status 1")
		default:
			return nil, fmt.Errorf("unexpected sudo call: %v", args)
		}
	}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	prompts := 0
	ctx := secret.WithHandler(
		context.Background(), passwordHandler("hunter2", &prompts),
	)
	out, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "ok" {
		t.Errorf("want ok, got %q", out)
	}
	if prompts != 1 {
		t.Errorf("want 1 prompt, got %d", prompts)
	}
	calls := fake.recorded()
	if len(calls) != 5 || !isProbe(calls[0].Args) ||
		!isReal(calls[1].Args) ||
		!isValidate(calls[2].Args, "-S") ||
		!isProbe(calls[3].Args) || !isReal(calls[4].Args) {
		t.Errorf("unexpected restricted-command calls: %+v", calls)
	}
}

// TestSudoTool_InvalidAuthMode_FailsClosed checks unknown modes.
func TestSudoTool_InvalidAuthMode_FailsClosed(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: "bogus"})

	_, err := tool.Run(context.Background(), []byte(`{"command":"id"}`))
	if err == nil || !strings.Contains(err.Error(), "invalid auth mode") {
		t.Fatalf("want invalid mode error, got %v", err)
	}
}

// TestSudoTool_NonOptionsExecutor_CredentialModeFails checks clear
// failure when the executor cannot carry stdin.
func TestSudoTool_NonOptionsExecutor_CredentialModeFails(t *testing.T) {
	tool := NewSudoTool("allow", &mockExecutor{Out: []byte("ok")})
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	_, err := tool.Run(context.Background(), []byte(`{"command":"id"}`))
	if err == nil || !strings.Contains(
		err.Error(), "stdin/env support",
	) {
		t.Fatalf("want executor support error, got %v", err)
	}
}

// TestSudoTool_NoSecretInLogsOrAudit checks the password never leaks.
func TestSudoTool_NoSecretInLogsOrAudit(t *testing.T) {
	var logs bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(oldLogger)

	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPrompt})

	ctx := secret.WithHandler(
		context.Background(), passwordHandler("hunter2", nil),
	)
	out, err := tool.Run(ctx, []byte(`{"command":"id"}`))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if strings.Contains(out, "hunter2") ||
		strings.Contains(logs.String(), "hunter2") {
		t.Error("password appeared in result or slog output")
	}
}

// TestSudoTool_Passwordless_ProbeFirst checks the probe guards the
// real command without prompting.
func TestSudoTool_Passwordless_ProbeFirst(t *testing.T) {
	fake := &fakeSudo{password: "hunter2"}
	tool := NewSudoTool("allow", fake)
	tool.SetSudoAuth(SudoAuth{Mode: SudoAuthPasswordless})

	out, err := tool.Run(
		context.Background(), []byte(`{"command":"id"}`),
	)
	if err == nil {
		t.Fatal("want password-required error")
	}
	if !strings.Contains(out, "a password is required") {
		t.Errorf("want probe output, got %q", out)
	}
	calls := fake.recorded()
	if len(calls) != 1 || !isProbe(calls[0].Args) {
		t.Errorf("want only probe, got %+v", calls)
	}
}

// TestSudoTool_Passwordless_CachedRunsCommand checks the real command
// still uses sudo -n after a successful probe.
func TestSudoTool_Passwordless_CachedRunsCommand(t *testing.T) {
	fake := &fakeSudo{password: "hunter2", authed: true}
	tool := NewSudoTool("allow", fake)

	out, err := tool.Run(
		context.Background(), []byte(`{"command":"id"}`),
	)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if out != "ok" {
		t.Errorf("want ok, got %q", out)
	}
	calls := fake.recorded()
	if len(calls) != 2 || !isProbe(calls[0].Args) ||
		!isReal(calls[1].Args) {
		t.Errorf("unexpected calls: %+v", calls)
	}
}
