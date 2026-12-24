package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"shmorby/internal/secret"
)

// byteSource returns a stateful reader over input.
func byteSource(input string) func(context.Context) (byte, error) {
	idx := 0

	return func(context.Context) (byte, error) {
		if idx >= len(input) {
			return 0, io.EOF
		}
		c := input[idx]
		idx++

		return c, nil
	}
}

// Reads a masked line without REPL input-state handling.
func readMaskedLine(
	ctx context.Context,
	next func(context.Context) (byte, error),
	out io.Writer,
) ([]byte, error) {
	return readMaskedLineWithAbort(ctx, next, out, nil)
}

// TestReadMaskedLine_SpacePreserved checks spaces are not trimmed.
func TestReadMaskedLine_SpacePreserved(t *testing.T) {
	var out bytes.Buffer
	val, err := readMaskedLine(
		context.Background(), byteSource("pa ss\r\n"), &out,
	)
	if err != nil {
		t.Fatalf("readMaskedLine: %v", err)
	}
	if string(val) != "pa ss" {
		t.Errorf("want %q, got %q", "pa ss", val)
	}
	if strings.Contains(out.String(), "pa ss") {
		t.Error("password echoed in clear")
	}
	if !strings.Contains(out.String(), "*****") {
		t.Errorf("want mask, got %q", out.String())
	}
}

// TestReadMaskedLine_Backspace checks editing removes the last byte.
func TestReadMaskedLine_Backspace(t *testing.T) {
	var out bytes.Buffer
	val, err := readMaskedLine(
		context.Background(), byteSource("abc\bX\n"), &out,
	)
	if err != nil {
		t.Fatalf("readMaskedLine: %v", err)
	}
	if string(val) != "abX" {
		t.Errorf("want abX, got %q", val)
	}
}

// TestReadMaskedLine_EscCancels checks Esc returns ErrCanceled.
func TestReadMaskedLine_EscCancels(t *testing.T) {
	var out bytes.Buffer
	_, err := readMaskedLine(
		context.Background(), byteSource("abc\x1b"), &out,
	)
	if !errors.Is(err, secret.ErrCanceled) {
		t.Fatalf("want ErrCanceled, got %v", err)
	}
}

// TestReadMaskedLine_CtrlC_Cancels checks Ctrl-C does not become
// part of the password.
func TestReadMaskedLine_ControlKey_Cancels(t *testing.T) {
	for _, key := range []byte{3, 26} {
		t.Run(fmt.Sprintf("key-%d", key), func(t *testing.T) {
			var out bytes.Buffer
			input := []byte{'a', 'b', 'c', key}
			_, err := readMaskedLine(
				context.Background(),
				byteSource(string(input)), &out,
			)
			if !errors.Is(err, secret.ErrCanceled) {
				t.Fatalf("want ErrCanceled, got %v", err)
			}
		})
	}
}

// TestReadMaskedLine_ContextCanceled checks cancellation unblocks.
func TestReadMaskedLine_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	next := func(ctx context.Context) (byte, error) {
		<-ctx.Done()

		return 0, ctx.Err()
	}
	cancel()

	var out bytes.Buffer
	_, err := readMaskedLine(ctx, next, &out)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
}

// TestReadMaskedLine_ContextCancelDiscardsPartialLine checks partial
// credentials are marked for discard on timeout.
func TestReadMaskedLine_ContextCancelDiscardsPartialLine(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	input := byteSource("abc")
	calls := 0
	next := func(ctx context.Context) (byte, error) {
		calls++
		if calls == 4 {
			cancel()
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		return input(ctx)
	}

	discarded := false
	var out bytes.Buffer
	_, err := readMaskedLineWithAbort(
		ctx, next, &out, func() { discarded = true },
	)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	if !discarded {
		t.Error("partial input was not marked for discard")
	}
}

// TestReadMaskedLine_CapsLength checks the 1024-byte limit.
func TestReadMaskedLine_CapsLength(t *testing.T) {
	var out bytes.Buffer
	val, err := readMaskedLine(
		context.Background(),
		byteSource(strings.Repeat("x", secret.MaxValueBytes+10)+"\n"),
		&out,
	)
	if err != nil {
		t.Fatalf("readMaskedLine: %v", err)
	}
	if len(val) != secret.MaxValueBytes {
		t.Errorf("len = %d, want %d", len(val), secret.MaxValueBytes)
	}
}

// TestREPL_SecretHandler_DispatchesToEventLoop checks the worker only
// sends a request; the event loop suspends spinner state.
func TestREPL_SecretHandler_DispatchesToEventLoop(t *testing.T) {
	r := &REPL{stdinTTY: true}
	spinnerDone := make(chan struct{})
	r.thinkingDone = make(chan struct{})
	r.thinkingSpinnerDone = spinnerDone
	go func(done <-chan struct{}) {
		<-done
		close(spinnerDone)
	}(r.thinkingDone)

	ctx, cancel := context.WithCancel(context.Background())
	handler := r.secretHandler()
	done := make(chan error, 1)
	go func() {
		_, err := handler(ctx, secret.Prompt{ID: "p1"})
		done <- err
	}()

	req := <-r.secretRequests()
	select {
	case <-r.thinkingDone:
		t.Fatal("worker changed spinner state")
	default:
	}

	cancel()
	r.handleSecretRequest(req)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("want context cancellation, got %v", err)
	}
	select {
	case <-spinnerDone:
	default:
		t.Error("event loop did not suspend spinner")
	}
}

// TestREPL_SecretHandler_PipedRefuses checks shared stdin is never read.
func TestREPL_SecretHandler_PipedRefuses(t *testing.T) {
	repl := &REPL{In: strings.NewReader("hunter2\n"), inRaw: false}
	handler := repl.secretHandler()

	_, err := handler(context.Background(), secret.Prompt{})
	if err == nil || !strings.Contains(
		err.Error(), "no interactive prompt",
	) {
		t.Fatalf("want piped refusal, got %v", err)
	}
}
