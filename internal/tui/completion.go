package tui

// Completion helpers provide slash-command completion for the TUI.

import (
	"strings"

	"gopkg.in/yaml.v3"
	"shmorby/internal/config"
)

// CompletionCommand describes a slash command and its description.
type CompletionCommand struct {
	Name        string
	Description string
}

// CompletionEngine provides slash-command completion by prefix matching.
type CompletionEngine struct {
	commands     []CompletionCommand
	configValues map[string]string
}

// NewCompletionEngine creates an engine with the standard slash commands.
func NewCompletionEngine() *CompletionEngine {
	return &CompletionEngine{
		commands: []CompletionCommand{
			{Name: "/help", Description: "Show this help"},
			{Name: "/config", Description: "Show the config write target"},
			{Name: "/set", Description: "Set and persist config"},
			{Name: "/unset", Description: "Remove a config override"},
			{Name: "/quit", Description: "Exit shmorby"},
			{Name: "/reset", Description: "Clear session history"},
			{Name: "/model", Description: "Choose platform and model"},
			{Name: "/platform", Description: "Choose a provider or model route"},
			{Name: "/apikey", Description: "Set API key for current provider"},
			{Name: "/agent", Description: "Switch agent mode (operate/diagnose/chat)"},
			{Name: "/scope", Description: "Show loaded scope files"},
			{Name: "/memory", Description: "Memory management"},
			{Name: "/context", Description: "Context compression stats"},
			{Name: "/log", Description: "Set log verbosity (debug/info/warn/error)"},
			{Name: "/tui", Description: "Toggle fullscreen mode"},
		},
	}
}

// Updates displayed config values for /set and /unset completions.
func (e *CompletionEngine) SetConfigValues(cfg config.Config) {
	keys := config.Registry()
	paths := make([]string, 0, len(keys))
	for _, key := range keys {
		if !key.Secret {
			paths = append(paths, key.Path)
		}
	}
	values := config.ConfigValues(cfg, paths)
	configValues := make(map[string]string, len(values))
	for _, key := range keys {
		if key.Secret {
			continue
		}
		value, exists := values[key.Path]
		if !exists {
			continue
		}
		text, ok := value.(string)
		if !ok {
			data, marshalErr := yaml.Marshal(value)
			if marshalErr != nil {
				continue
			}
			text = strings.Join(strings.Fields(string(data)), " ")
		}
		if text == "" {
			text = `""`
		}
		runes := []rune(text)
		if len(runes) > 48 {
			text = string(runes[:45]) + "..."
		}
		configValues[key.Path] = text
	}
	e.configValues = configValues
}

// Complete returns commands matching the given input prefix.
// Returns nil when input does not start with "/".
func (e *CompletionEngine) Complete(input string) []CompletionCommand {
	if !strings.HasPrefix(input, "/") {
		return nil
	}
	if strings.HasPrefix(input, "/set ") ||
		strings.HasPrefix(input, "/unset ") {
		return e.completeConfigPath(input)
	}
	prefix := strings.ToLower(input)
	var matches []CompletionCommand
	for _, cmd := range e.commands {
		if strings.HasPrefix(cmd.Name, prefix) {
			matches = append(matches, cmd)
		}
	}
	return matches
}

func (e *CompletionEngine) completeConfigPath(
	input string,
) []CompletionCommand {
	fields := strings.Fields(input)
	arg := 1
	yamlOnly := false
	for arg < len(fields) && strings.HasPrefix(fields[arg], "--") {
		switch fields[arg] {
		case "--yaml":
			yamlOnly = true
			arg++
		case "--session", "--save", "--string", "--force":
			arg++
		case "--file":
			if arg+1 >= len(fields) {
				return nil
			}
			arg += 2
		default:
			return nil
		}
	}
	if arg < len(fields) && (len(fields) > arg+1 ||
		strings.HasSuffix(input, " ")) {
		return nil
	}
	prefix := ""
	if arg < len(fields) {
		prefix = strings.ToLower(fields[arg])
	}
	var matches []CompletionCommand
	for _, key := range config.Registry() {
		if key.Secret || yamlOnly && key.Kind != config.KindYAML &&
			key.Kind != config.KindStringList ||
			!strings.HasPrefix(strings.ToLower(key.Path), prefix) {
			continue
		}
		value := e.configValues[key.Path]
		if value == "" {
			value = "<unset>"
		}
		matches = append(matches, CompletionCommand{
			Name: key.Path, Description: "current: " + value,
		})
	}
	return matches
}

// All returns all registered commands.
func (e *CompletionEngine) All() []CompletionCommand {
	out := make([]CompletionCommand, len(e.commands))
	copy(out, e.commands)
	return out
}
