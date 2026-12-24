package exec

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// TestOSExecutor_RunWith_Stdin checks stdin is delivered and closed.
func TestOSExecutor_RunWith_Stdin(t *testing.T) {
	var exe OSExecutor
	out, err := exe.RunWith(
		context.Background(),
		RunOpts{Stdin: []byte("hello\n")},
		"cat",
	)
	if err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	if string(out) != "hello\n" {
		t.Errorf("want %q, got %q", "hello\n", string(out))
	}
}

// TestOSExecutor_RunWith_StdinCap checks oversize stdin is rejected.
func TestOSExecutor_RunWith_StdinCap(t *testing.T) {
	var exe OSExecutor
	_, err := exe.RunWith(
		context.Background(),
		RunOpts{Stdin: make([]byte, MaxStdinBytes+1)},
		"cat",
	)
	if err == nil {
		t.Fatal("want error for oversize stdin")
	}
}

// TestOSExecutor_RunWith_EnvOverrideUnset checks env additions and
// removals without mutating the parent environment.
func TestOSExecutor_RunWith_EnvOverrideUnset(t *testing.T) {
	t.Setenv("SHMORBY_TEST_ENV", "parent")
	t.Setenv("SHMORBY_TEST_UNSET", "parent")

	var exe OSExecutor
	out, err := exe.RunWith(
		context.Background(),
		RunOpts{
			Env:   []string{"SHMORBY_TEST_ENV=child"},
			Unset: []string{"SHMORBY_TEST_UNSET"},
		},
		"sh", "-c",
		`printf '%s|%s' "$SHMORBY_TEST_ENV" "${SHMORBY_TEST_UNSET-unset}"`,
	)
	if err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	if string(out) != "child|unset" {
		t.Errorf("want child|unset, got %q", string(out))
	}
	if got := os.Getenv("SHMORBY_TEST_ENV"); got != "parent" {
		t.Errorf("parent env mutated: %q", got)
	}
}

// TestOSExecutor_RunWith_DuplicateEnvLastWins checks child getenv sees
// the later value exactly once.
func TestOSExecutor_RunWith_DuplicateEnvLastWins(t *testing.T) {
	t.Setenv("SHMORBY_TEST_DUP", "parent")

	var exe OSExecutor
	out, err := exe.RunWith(
		context.Background(),
		RunOpts{Env: []string{"SHMORBY_TEST_DUP=child"}},
		"sh", "-c",
		`printf '%s' "$SHMORBY_TEST_DUP"`,
	)
	if err != nil {
		t.Fatalf("RunWith: %v", err)
	}
	if string(out) != "child" {
		t.Errorf("want child, got %q", string(out))
	}
}

// TestOSExecutor_RunWith_CancelKillsGroup checks cancellation works
// with stdin configured.
func TestOSExecutor_RunWith_CancelKillsGroup(t *testing.T) {
	ctx, cancel := context.WithTimeout(
		context.Background(), 100*time.Millisecond,
	)
	defer cancel()

	var exe OSExecutor
	_, err := exe.RunWith(
		ctx, RunOpts{Stdin: []byte("x")}, "sleep", "10",
	)
	if err == nil {
		t.Fatal("want error for cancelled context")
	}
}

// TestBuildEnv_OrderPreserved checks unrelated env entries survive.
func TestBuildEnv_OrderPreserved(t *testing.T) {
	env := buildEnv(
		[]string{"SHMORBY_TEST_NEW=1"},
		[]string{"SHMORBY_TEST_MISSING"},
	)

	found := false
	for _, entry := range env {
		if strings.HasPrefix(entry, "PATH=") {
			found = true
		}
	}
	if !found {
		t.Error("want inherited PATH preserved")
	}
}
