//go:build !windows

package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// TestREPL_ReadInputByte_TimeoutDoesNotConsumeNextLine checks a
// canceled terminal-style read leaves future input available.
func TestREPL_ReadInputByte_TimeoutDoesNotConsumeNextLine(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	repl := &REPL{In: reader, stdinTTY: true}
	ctx, cancel := context.WithTimeout(
		context.Background(), 40*time.Millisecond,
	)
	defer cancel()

	_, err = repl.readInputByte(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}

	if _, err := writer.Write([]byte("next\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	got, err := repl.readInputByte(nil)
	if err != nil {
		t.Fatalf("read next line: %v", err)
	}
	if got != 'n' {
		t.Errorf("want 'n', got %q", got)
	}
}

// TestREPL_PrepareInputPrompt_ClearsStaleDiscard checks a new prompt
// accepts input when no canceled-secret bytes remain buffered.
func TestREPL_PrepareInputPrompt_ClearsStaleDiscard(t *testing.T) {
	repl := &REPL{In: strings.NewReader("")}
	repl.discardSecretLine()
	repl.prepareInputPrompt()
	repl.In = strings.NewReader("next\n")

	got, err := repl.readInputByte(nil)
	if err != nil {
		t.Fatalf("read input: %v", err)
	}
	if got != 'n' {
		t.Errorf("want 'n', got %q", got)
	}
}

// TestREPL_PrepareInputPrompt_DiscardsBufferedLine checks late secret
// input is flushed before a new prompt accepts input.
func TestREPL_PrepareInputPrompt_DiscardsBufferedLine(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	defer reader.Close()
	defer writer.Close()

	repl := &REPL{
		In:           reader,
		pendingInput: []byte{'p'},
	}
	repl.discardSecretLine()
	if _, err := writer.Write([]byte("artial\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	repl.prepareInputPrompt()
	if _, err := writer.Write([]byte("next\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	got, err := repl.readInputByte(nil)
	if err != nil {
		t.Fatalf("read input: %v", err)
	}
	if got != 'n' {
		t.Errorf("want 'n', got %q", got)
	}
}
