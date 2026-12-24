package tui

import (
	"context"
	"fmt"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"shmorby/internal/secret"
)

// SecretPrompt is an active out-of-band credential prompt.
type SecretPrompt struct {
	ID       string
	Tool     string
	Command  string
	Prompt   string
	Context  context.Context
	Response chan secret.Response
}

type secretReqMsg struct {
	prompt SecretPrompt
}

type secretExpiredMsg struct {
	id string
}

// Creates the masked password input widget.
func newSecretInput() textinput.Model {
	ti := textinput.New()
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '•'
	ti.Prompt = "sudo password: "
	ti.CharLimit = secret.MaxValueBytes

	return ti
}

// Reads credential requests from the backend.
func (m Model) listenSecretReqs() tea.Cmd {
	return func() tea.Msg {
		prompt, ok := <-m.secretReqChan
		if !ok {
			return nil
		}

		return secretReqMsg{prompt: prompt}
	}
}

// Reads credential prompt expiry events.
func (m Model) listenSecretExpirations() tea.Cmd {
	return func() tea.Msg {
		id, ok := <-m.secretExpireChan
		if !ok {
			return nil
		}

		return secretExpiredMsg{id: id}
	}
}

// Returns the TUI handler for out-of-band credentials. The handler
// never logs or persists the response.
func (m Model) backendSecretHandler() secret.Handler {
	if m.secretReqChan == nil {
		return nil
	}

	return func(
		ctx context.Context, req secret.Prompt,
	) (secret.Response, error) {
		reqCtx, cancel := context.WithCancel(ctx)
		defer cancel()

		respCh := make(chan secret.Response)
		prompt := SecretPrompt{
			ID:       req.ID,
			Tool:     req.Tool,
			Command:  req.Command,
			Prompt:   req.Prompt,
			Context:  reqCtx,
			Response: respCh,
		}

		select {
		case m.secretReqChan <- prompt:
		case <-reqCtx.Done():
			return secret.Response{}, reqCtx.Err()
		}

		go func() {
			<-reqCtx.Done()
			select {
			case m.secretExpireChan <- req.ID:
			default:
			}
		}()

		select {
		case resp := <-respCh:
			return resp, nil
		case <-reqCtx.Done():
			return secret.Response{}, reqCtx.Err()
		}
	}
}

// Routes keys to the active password widget. No key is added to
// input history or suggestion state.
func (m Model) handleSecretKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEnter:
		prompt := m.secretPrompt
		val := []byte(m.secretInput.Value())
		m.secretInput.Reset()
		m.secretPrompt = nil
		m.textarea.Focus()
		m.respondSecret(prompt, secret.Response{Value: val})

		return m, nil
	case tea.KeyEsc:
		prompt := m.secretPrompt
		m.secretInput.Reset()
		m.secretPrompt = nil
		m.textarea.Focus()
		m.respondSecret(prompt, secret.Response{
			Err: secret.ErrCanceled,
		})

		return m, nil
	case tea.KeyCtrlC:
		prompt := m.secretPrompt
		m.secretInput.Reset()
		m.secretPrompt = nil
		m.textarea.Focus()
		m.respondSecret(prompt, secret.Response{
			Err: secret.ErrCanceled,
		})
		if m.cancel != nil {
			m.cancel()
		}

		return m, tea.Quit
	case tea.KeyCtrlZ:
		return m, tea.Suspend
	}

	var cmd tea.Cmd
	m.secretInput, cmd = m.secretInput.Update(msg)

	return m, cmd
}

// Delivers a response unless the request context has expired.
func (m Model) respondSecret(
	prompt *SecretPrompt, resp secret.Response,
) {
	ctx := prompt.Context
	if ctx == nil {
		ctx = context.Background()
	}

	select {
	case prompt.Response <- resp:
	case <-ctx.Done():
		secret.Zero(resp.Value)
	}
}

// Renders the credential box. The value is never rendered in clear.
func (m Model) renderSecretPrompt(width int) string {
	if m.secretPrompt == nil {
		return ""
	}

	borderWidth := width - 4
	if borderWidth < 10 {
		borderWidth = 10
	}
	border := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(m.theme.PermPrompt.GetForeground()).
		Width(borderWidth).
		Padding(0, 1)

	content := fmt.Sprintf(
		"tool: %s\ncommand: %s\n%s",
		m.secretPrompt.Tool,
		m.secretPrompt.Command,
		m.secretInput.View(),
	)
	submit := m.theme.PermAllow.Render("[enter] submit")
	cancel := m.theme.PermDeny.Render("[esc] cancel")
	content += "\n" + submit + "   " + cancel

	return border.Render(content)
}
