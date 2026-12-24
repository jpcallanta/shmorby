//go:build !windows

package health

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// recordingSudo records probe arguments.
type recordingSudo struct {
	mu   sync.Mutex
	args [][]string
	out  []byte
	err  error
}

// Run records the call and returns canned results.
func (r *recordingSudo) Run(
	_ context.Context, name string, args ...string,
) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.args = append(r.args, append([]string{name}, args...))

	return r.out, r.err
}

// passwordRequired returns a probe failure.
func passwordRequired() ([]byte, error) {
	return []byte("sudo: a password is required"),
		errors.New("exit status 1")
}

// TestCheckSudoWithConfig_PromptInteractive checks prompt mode.
func TestCheckSudoWithConfig_PromptInteractive(t *testing.T) {
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "prompt", Interactive: true})
	if res.Status != "ok" {
		t.Errorf("status = %q, want ok", res.Status)
	}
	if !strings.Contains(res.Details, "not validated") {
		t.Errorf("details = %q", res.Details)
	}
	if len(exe.args) != 1 || strings.Join(exe.args[0], " ") !=
		"sudo -n true" {
		t.Errorf("unexpected probe args: %v", exe.args)
	}
}

// TestCheckSudoWithConfig_PromptNonInteractive checks headless refusal.
func TestCheckSudoWithConfig_PromptNonInteractive(t *testing.T) {
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "prompt"})
	if res.Status != "degraded" {
		t.Errorf("status = %q, want degraded", res.Status)
	}
	if !strings.Contains(res.Details, "file or askpass") {
		t.Errorf("details = %q", res.Details)
	}
}

// TestCheckSudoWithConfig_CachedTimestamp checks a probe success wins.
func TestCheckSudoWithConfig_CachedTimestamp(t *testing.T) {
	exe := &recordingSudo{}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "prompt", Interactive: false})
	if res.Status != "ok" {
		t.Errorf("status = %q, want ok", res.Status)
	}
}

// TestCheckSudoWithConfig_FileValid checks a valid password file.
func TestCheckSudoWithConfig_FileValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(path, []byte("hunter2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "file", PasswordFile: path})
	if res.Status != "ok" {
		t.Errorf("status = %q, details %q", res.Status, res.Details)
	}
	if strings.Contains(res.Details, "hunter2") {
		t.Error("secret leaked into details")
	}
}

// TestCheckSudoWithConfig_FileInsecure checks mode enforcement.
func TestCheckSudoWithConfig_FileInsecure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pass")
	if err := os.WriteFile(path, []byte("hunter2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "file", PasswordFile: path})
	if res.Status != "degraded" {
		t.Errorf("status = %q, want degraded", res.Status)
	}
	if !strings.Contains(res.Details, "chmod 600") {
		t.Errorf("details = %q", res.Details)
	}
}

// TestCheckSudoWithConfig_AskpassValid checks helper validation.
func TestCheckSudoWithConfig_AskpassValid(t *testing.T) {
	path := filepath.Join(t.TempDir(), "askpass")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "askpass", Askpass: path})
	if res.Status != "ok" {
		t.Errorf("status = %q, details %q", res.Status, res.Details)
	}
}

// TestCheckSudoWithConfig_AskpassInvalid checks helper rejection.
func TestCheckSudoWithConfig_AskpassInvalid(t *testing.T) {
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "askpass", Askpass: "relative"})
	if res.Status != "degraded" {
		t.Errorf("status = %q, want degraded", res.Status)
	}
}

// TestCheckSudoWithConfig_Denied checks denied output is surfaced.
func TestCheckSudoWithConfig_Denied(t *testing.T) {
	exe := &recordingSudo{
		out: []byte("user is not in the sudoers file"),
		err: errors.New("exit status 1"),
	}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "prompt", Interactive: true})
	if res.Status != "degraded" {
		t.Errorf("status = %q, want degraded", res.Status)
	}
	if !strings.Contains(res.Details, "sudoers") {
		t.Errorf("details = %q", res.Details)
	}
}

// TestCheckSudoWithConfig_InvalidMode checks unknown modes fail closed
// even when the cached timestamp probe succeeds.
func TestCheckSudoWithConfig_InvalidMode(t *testing.T) {
	exe := &recordingSudo{}

	res := CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "bogus"})
	if res.Status != "degraded" {
		t.Errorf("status = %q, want degraded", res.Status)
	}
	if len(exe.args) != 0 {
		t.Errorf("invalid mode should not probe: %v", exe.args)
	}
}

// TestCheckSudoWithConfig_NoValidation checks sudo -v is never run.
func TestCheckSudoWithConfig_NoValidation(t *testing.T) {
	out, err := passwordRequired()
	exe := &recordingSudo{out: out, err: err}

	CheckSudoWithConfig(context.Background(), exe,
		SudoInfo{Auth: "file", PasswordFile: "/does/not/exist"})

	for _, args := range exe.args {
		for _, arg := range args {
			if arg == "-v" {
				t.Fatalf("doctor ran sudo -v: %v", args)
			}
		}
	}
}
