package tui

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"shmorby/internal/secret"
)

// newSecretTestModel returns a Model with a prompt channel ready.
func newSecretTestModel() Model {
	return NewModel(Config{})
}

// TestModel_SecretPrompt_RendersMasked checks the value is masked.
func TestModel_SecretPrompt_RendersMasked(t *testing.T) {
	m := newSecretTestModel()
	m.width = 80
	m.secretPrompt = &SecretPrompt{
		ID: "1", Tool: "sudo", Command: "id",
		Response: make(chan secret.Response, 1),
	}
	m.secretInput.SetValue("hunter2")
	m.secretInput.Focus()

	view := m.renderSecretPrompt(80)
	if strings.Contains(view, "hunter2") {
		t.Errorf("password rendered in clear: %q", view)
	}
	if !strings.Contains(view, "submit") ||
		!strings.Contains(view, "cancel") {
		t.Errorf("missing prompt actions: %q", view)
	}
	if !strings.Contains(view, "command: id") {
		t.Errorf("missing redacted command: %q", view)
	}
}

// TestModel_SecretPrompt_EnterSubmits checks submit and state reset.
func TestModel_SecretPrompt_EnterSubmits(t *testing.T) {
	m := newSecretTestModel()
	resp := make(chan secret.Response, 1)
	m.secretPrompt = &SecretPrompt{ID: "1", Response: resp}
	m.secretInput.Focus()
	m.secretInput.SetValue("hunter2")

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	next, ok := updated.(Model)
	if !ok {
		t.Fatal("Update did not return Model")
	}
	if next.secretPrompt != nil {
		t.Error("prompt not cleared")
	}
	if next.secretInput.Value() != "" {
		t.Error("input not cleared")
	}
	if next.inputHistory.Size() != 0 {
		t.Error("password added to history")
	}

	got := <-resp
	if string(got.Value) != "hunter2" {
		t.Errorf("want hunter2, got %q", got.Value)
	}
}

// TestModel_SecretPrompt_EscCancels checks Esc returns ErrCanceled.
func TestModel_SecretPrompt_EscCancels(t *testing.T) {
	m := newSecretTestModel()
	resp := make(chan secret.Response, 1)
	m.secretPrompt = &SecretPrompt{ID: "1", Response: resp}
	m.secretInput.Focus()

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	next := updated.(Model)
	if next.secretPrompt != nil {
		t.Error("prompt not cleared")
	}
	got := <-resp
	if !errors.Is(got.Err, secret.ErrCanceled) {
		t.Errorf("want ErrCanceled, got %v", got.Err)
	}
}

// TestModel_SecretPrompt_ExpiryClears checks a matching expiry clears
// the prompt and restores the normal input.
func TestModel_SecretPrompt_ExpiryClears(t *testing.T) {
	m := newSecretTestModel()
	m.secretPrompt = &SecretPrompt{
		ID: "abc", Response: make(chan secret.Response, 1),
	}
	m.secretInput.Focus()
	m.textarea.Blur()

	updated, _ := m.Update(secretExpiredMsg{id: "abc"})
	next := updated.(Model)
	if next.secretPrompt != nil {
		t.Error("expired prompt not cleared")
	}
	if !next.textarea.Focused() {
		t.Error("normal input not restored")
	}
}

// TestModel_SecretPrompt_IgnoresOtherExpiry checks IDs are matched.
func TestModel_SecretPrompt_IgnoresOtherExpiry(t *testing.T) {
	m := newSecretTestModel()
	m.secretPrompt = &SecretPrompt{
		ID: "abc", Response: make(chan secret.Response, 1),
	}

	updated, _ := m.Update(secretExpiredMsg{id: "other"})
	next := updated.(Model)
	if next.secretPrompt == nil {
		t.Error("wrong expiry cleared prompt")
	}
}

// TestModel_BackendSecretHandler_Timeout checks a deadline clears the
// handler without hanging.
func TestModel_BackendSecretHandler_Timeout(t *testing.T) {
	m := newSecretTestModel()
	ctx, cancel := context.WithTimeout(
		context.Background(), 30*time.Millisecond,
	)
	defer cancel()
	ctx = secret.WithHandler(ctx, m.backendSecretHandler())

	errCh := make(chan error, 1)
	go func() {
		_, err := secret.Request(ctx, secret.Prompt{ID: "p1"})
		errCh <- err
	}()

	select {
	case <-m.secretReqChan:
	case <-time.After(time.Second):
		t.Fatal("secret prompt was not delivered")
	}

	select {
	case err := <-errCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want DeadlineExceeded, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("handler did not return after deadline")
	}
}

// TestSecretPrompt_KeysDoNotReachTextarea checks secret input is isolated.
func TestSecretPrompt_KeysDoNotReachTextarea(t *testing.T) {
	m := newSecretTestModel()
	m.textarea.SetValue("existing input")
	m.inputHistory.Add("previous input")
	m.secretPrompt = &SecretPrompt{
		ID: "s1", Response: make(chan secret.Response, 1),
	}
	m.secretInput.Focus()

	updated, _ := m.Update(tea.KeyMsg{
		Type: tea.KeyRunes, Runes: []rune{'x'},
	})
	m = updated.(Model)
	if got := m.textarea.Value(); got != "existing input" {
		t.Errorf("want textarea %q, got %q", "existing input", got)
	}
	if got := m.inputHistory.Size(); got != 1 {
		t.Errorf("want history size 1, got %d", got)
	}
	if got := m.secretInput.Value(); got != "x" {
		t.Errorf("want secret input %q, got %q", "x", got)
	}
}

// TestSecretPrompt_CtrlCLeavesPromptOpen preserves clipboard precedence.
func TestSecretPrompt_CtrlCLeavesPromptOpen(t *testing.T) {
	m := newSecretTestModel()
	m.secretPrompt = &SecretPrompt{
		ID: "s1", Response: make(chan secret.Response, 1),
	}

	updated, cmd := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC})
	m = updated.(Model)
	if cmd != nil {
		t.Fatal("Ctrl+C should not quit during a credential prompt")
	}
	if m.secretPrompt == nil {
		t.Fatal("Ctrl+C should leave the credential prompt open")
	}
}

// TestModel_SecretPrompt_PermissionWins checks approval keys are not
// stolen by the password widget.
func TestModel_SecretPrompt_PermissionWins(t *testing.T) {
	m := newSecretTestModel()
	m.permission = &PermissionPrompt{
		ApprovalID: "a1",
		Choice:     make(chan PermissionChoice, 1),
	}
	m.secretPrompt = &SecretPrompt{
		ID: "s1", Response: make(chan secret.Response, 1),
	}
	m.secretInput.Focus()

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	next := updated.(Model)
	if next.permission == nil {
		t.Fatal("permission prompt not handled")
	}
	if next.secretPrompt == nil {
		t.Error("password prompt should remain pending")
	}
}
