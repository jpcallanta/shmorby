// Package tui implements the Bubbletea-based terminal UI.
package tui

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"shmorby/internal/llm"
)

// partialANSI matches ANSI escape sequences with an optional final
// letter terminator. Used with ReplaceAllStringFunc to strip only
// incomplete sequences (no terminator letter).
var partialANSI = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]?`)

// fullANSI matches all ANSI escape sequences.
var fullANSI = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// StripANSI removes all ANSI escape sequences from s.
func StripANSI(s string) string {
	return fullANSI.ReplaceAllString(s, "")
}

// StripPartialANSI removes incomplete ANSI escape sequences from s
// while keeping complete sequences intact.
func StripPartialANSI(s string) string {
	return partialANSI.ReplaceAllStringFunc(s, func(match string) string {
		last := match[len(match)-1]
		if (last >= 'a' && last <= 'z') || (last >= 'A' && last <= 'Z') {
			return match
		}
		return ""
	})
}

// renderStatus returns the status line content.
func (m Model) renderStatus() string {
	providerName := "none"
	if m.provider != nil {
		providerName = m.provider.Name()
	}
	if providerName == "opencode_zen" && llm.IsOpenCodeGoModel(m.model) {
		providerName = llm.OpenCodeGoPlatform
	}
	modeStyle := m.theme.ModeOperate
	if m.mode == "diagnose" {
		modeStyle = m.theme.ModeDiag
	} else if m.mode == "chat" {
		modeStyle = m.theme.ModeChat
	}
	var parts []string

	if m.running && m.spinner.View() != "" {
		elapsed := time.Since(m.startTime).Round(time.Second)
		parts = append(parts, fmt.Sprintf(
			"%s (%s)",
			m.spinner.View(),
			elapsed,
		))
	}

	parts = append(parts,
		m.theme.StatusKey.Render("agent:")+
			" "+modeStyle.Render(m.mode),
		m.theme.StatusKey.Render("provider:")+
			" "+m.theme.StatusValue.Render(providerName),
		m.theme.StatusKey.Render("model:")+
			" "+m.theme.StatusValue.Render(m.model),
	)
	if m.configOverrider != nil {
		cfg := m.configOverrider.Config()
		if effort := llm.EffectiveReasoningEffort(cfg, m.model); effort != "" {
			parts = append(parts,
				m.theme.StatusKey.Render("reasoning:")+" "+
					m.theme.StatusValue.Render(effort),
			)
		}
	}
	if m.viewport.SelectionMode() {
		parts = append(parts,
			m.theme.StatusKey.Render("mode:")+
				" "+m.theme.StatusValue.Render("[SELECT]"),
		)
	}
	if m.copyNotify != "" && time.Since(m.copyNotifyTime) < 2*time.Second {
		parts = append(parts,
			m.theme.StatusValue.Render(m.copyNotify),
		)
	}
	parts = append(parts,
		m.theme.StatusKey.Render("log:")+
			" "+m.theme.StatusValue.Render(m.logLevel.String()),
	)
	if m.ctxStats != nil && !m.running {
		ctx := fmt.Sprintf("ctx:%s/%s",
			formatTokens(m.ctxStats.EstimatedTokens),
			formatTokens(m.ctxStats.ContextWindow))
		if m.ctxStats.Fallback {
			ctx += "?"
		}
		if m.ctxStats.Compressions > 0 {
			ctx += fmt.Sprintf(" (compressed %dx)", m.ctxStats.Compressions)
		}
		parts = append(parts,
			m.theme.StatusKey.Render("")+
				" "+m.theme.StatusValue.Render(ctx))
	}
	result := strings.Join(parts, " │ ")
	if w := m.width - 2; w > 0 && lipgloss.Width(result) > w {
		result = lipgloss.NewStyle().MaxWidth(w).Render(result)
	}

	return result
}

// renderLogSection renders expanded log entries.
func (m Model) renderLogSection() string {
	var b strings.Builder
	vpWidth := m.viewport.Width()
	if vpWidth <= 0 {
		vpWidth = 60
	}
	b.WriteString(logSep(vpWidth, fmt.Sprintf(
		"log (%d)", len(m.logEntries),
	)))

	start := 0
	if len(m.logEntries) > m.logDisplayLimit {
		start = len(m.logEntries) - m.logDisplayLimit
	}
	for _, entry := range m.logEntries[start:] {
		b.WriteString(m.renderLogEntry(entry))
	}

	b.WriteString(logEndSep(vpWidth, "log"))
	return b.String()
}

// renderLogEntry formats a single log entry with level icon and color.
func (m Model) renderLogEntry(entry LogEntry) string {
	vpWidth := m.viewport.Width()
	if vpWidth < 1 {
		vpWidth = 1
	}
	icon, style := logLevelStyle(entry.Level)
	ts := entry.Time.Format("15:04:05")
	text := fmt.Sprintf("  %s %s — %s", icon, ts, entry.Message)
	return style.Width(vpWidth).Render(text) + "\n"
}

// logLevelStyle returns the icon and lipgloss style for a log level.
func logLevelStyle(l slog.Level) (string, lipgloss.Style) {
	switch {
	case l <= slog.LevelDebug:
		return "[·]", lipgloss.NewStyle().Foreground(Overlay2)
	case l >= slog.LevelError:
		return "[✗]", lipgloss.NewStyle().Foreground(Red)
	case l >= slog.LevelWarn:
		return "[!]", lipgloss.NewStyle().Foreground(Yellow)
	default:
		return "[i]", lipgloss.NewStyle().Foreground(Sapphire)
	}
}

// renderThinkingBlock renders the expanded thinking section.
func (m Model) renderThinkingBlock() string {
	var b strings.Builder
	vpWidth := m.viewport.Width()
	if vpWidth <= 0 {
		vpWidth = 60
	}
	elapsed := m.thinking.Elapsed().Round(time.Second)
	tokens := m.thinking.Tokens()
	b.WriteString(logSep(vpWidth, fmt.Sprintf(
		"💭 thinking (%s · %d tokens)", elapsed, tokens,
	)))
	for _, line := range m.thinking.Lines() {
		b.WriteString(m.theme.AgentReply.Width(vpWidth).Render("  "+line) + "\n")
	}
	b.WriteString(logEndSep(vpWidth, "thinking"))
	return b.String()
}

// renderThinkingPreview renders a single-line thinking preview.
func (m Model) renderThinkingPreview() string {
	vpWidth := m.viewport.Width()
	if vpWidth <= 0 {
		vpWidth = 60
	}
	elapsed := m.thinking.Elapsed().Round(time.Second)
	tokens := m.thinking.Tokens()
	lines := m.thinking.Lines()
	preview := ""
	if len(lines) > 0 {
		preview = lines[0]
		if len(preview) > 40 {
			preview = preview[:40] + "…"
		}
	}
	return logSep(vpWidth, fmt.Sprintf(
		"💭 thinking (%s · %d tokens) %s",
		elapsed, tokens, preview,
	))
}

// logSep returns a labeled separator for log/thinking sections.
func logSep(width int, label string) string {
	prefix := strings.Repeat("─", 3)
	suffixLen := width - len(prefix) - len(label) - 6
	if suffixLen < 0 {
		suffixLen = 0
	}
	suffix := strings.Repeat("─", suffixLen)
	return lipgloss.NewStyle().Foreground(Sapphire).Render(
		prefix+" "+label+" "+suffix,
	) + "\n"
}

// logEndSep returns a closing separator for log/thinking sections.
func logEndSep(width int, label string) string {
	return logSep(width, "end "+label)
}

// formatTokens formats a token count for display, e.g. 42000 → "42k".
func formatTokens(n int) string {
	return llm.FormatTokenCount(n)
}
