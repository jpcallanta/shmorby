package tui

import (
	"strings"
	"testing"

	"shmorby/internal/config"
)

func TestComplete_NoPrefix(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("hello")
	if matches != nil {
		t.Errorf("want nil, got %d matches", len(matches))
	}
}

func TestComplete_Slash(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/")
	if len(matches) != 15 {
		t.Errorf("want 15 commands, got %d", len(matches))
	}
}

func TestComplete_ConfigPath(t *testing.T) {
	e := NewCompletionEngine()
	e.SetConfigValues(config.DefaultConfig())
	matches := e.Complete("/set context.")
	if len(matches) == 0 {
		t.Fatal("expected config key completions")
	}
	for _, match := range matches {
		if !strings.HasPrefix(match.Name, "context.") {
			t.Errorf("unexpected completion %q", match.Name)
		}
		if match.Name == "context.mode" && match.Description != "current: auto" {
			t.Errorf("context.mode description = %q, want current value",
				match.Description)
		}
	}
}

func TestComplete_ConfigPathStopsBeforeValue(t *testing.T) {
	e := NewCompletionEngine()
	for _, input := range []string{
		"/set context.threshold ",
		"/set context.threshold 0.8",
		"/set --yaml mcp.servers ",
	} {
		if got := e.Complete(input); len(got) != 0 {
			t.Errorf("Complete(%q) returned %d keys after path", input, len(got))
		}
	}
}

func TestComplete_ConfigPathAfterOptions(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/set --session --file /tmp/cfg context.")
	if len(matches) == 0 {
		t.Fatal("expected config completion after options")
	}
	for _, match := range matches {
		if !strings.HasPrefix(match.Name, "context.") {
			t.Errorf("unexpected completion %q", match.Name)
		}
	}
}

func TestComplete_YAMLOnlyKeys(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/set --yaml permission.")
	if len(matches) == 0 {
		t.Fatal("expected collection key completions")
	}
	for _, match := range matches {
		if match.Name != "permission.presets" &&
			match.Name != "permission.rules" {
			t.Errorf("unexpected YAML completion %q", match.Name)
		}
	}
}

func TestComplete_Narrow(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/q")
	if len(matches) != 1 {
		t.Fatalf("want 1 match, got %d", len(matches))
	}
	if matches[0].Name != "/quit" {
		t.Errorf("want /quit, got %s", matches[0].Name)
	}
}

func TestComplete_CaseInsensitive(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/QUIT")
	if len(matches) != 1 {
		t.Fatalf("want 1 match, got %d", len(matches))
	}
	if matches[0].Name != "/quit" {
		t.Errorf("want /quit, got %s", matches[0].Name)
	}
}

func TestComplete_AgentPrefix(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/a")
	if len(matches) != 2 {
		t.Fatalf("want 2 matches (/agent, /apikey), got %d",
			len(matches))
	}
	found := make(map[string]bool)
	for _, m := range matches {
		found[m.Name] = true
	}
	if !found["/agent"] {
		t.Error("want /agent in matches")
	}
	if !found["/apikey"] {
		t.Error("want /apikey in matches")
	}
}

func TestComplete_NoMatch(t *testing.T) {
	e := NewCompletionEngine()
	matches := e.Complete("/zzz")
	if len(matches) != 0 {
		t.Errorf("want 0 matches, got %d", len(matches))
	}
}

func TestAll(t *testing.T) {
	e := NewCompletionEngine()
	all := e.All()
	if len(all) != 15 {
		t.Errorf("want 15 commands, got %d", len(all))
	}
}
