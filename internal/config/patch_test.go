package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestSetPath_ReplacesScalar_PreservesInlineComment(t *testing.T) {
	src := []byte("provider: ollama # local\nmodel: llama\n")
	got, err := SetPath(src, "provider", []byte("openai"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	want := "provider: openai # local\nmodel: llama\n"
	if string(got) != want {
		t.Fatalf("SetPath() = %q, want %q", got, want)
	}
}

func TestSetPath_InsertsNestedMapping(t *testing.T) {
	src := []byte("tools:\n  timeout: 20\n")
	got, err := SetPath(src, "tools.webfetch.enabled", []byte("true"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	if !strings.Contains(string(got), "  webfetch:\n    enabled: true\n") {
		t.Fatalf("SetPath() did not insert nested key: %q", got)
	}
}

func TestSetPath_EmptyMap_PreservesInlineComment(t *testing.T) {
	src := []byte("models: {} # keep\n")
	got, err := SetPath(src, `models["gpt-4o"].context_window`,
		[]byte("128000"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	if !strings.Contains(string(got), "models: # keep\n") {
		t.Errorf("inline comment was lost: %q", got)
	}
}

func TestSetPath_PreservesFlowStyle(t *testing.T) {
	src := []byte("models: {}\n")
	got, err := SetPath(src, "models",
		[]byte("gpt-4o:\n  context_window: 128000\n"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	if !strings.Contains(string(got), "models: {gpt-4o:") {
		t.Errorf("flow style was not preserved: %q", got)
	}
}

func TestSetPath_BlockScalar(t *testing.T) {
	src := []byte("scope:\n  workdir: |\n    old text\n  instructions: []\n")
	got, err := SetPath(src, "scope.workdir",
		[]byte("|-\n  new text\n"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(got, &cfg); err != nil {
		t.Fatalf("patched YAML is invalid: %v\n%s", err, got)
	}
	if cfg.Scope.Workdir != "new text" {
		t.Errorf("workdir = %q, want block scalar content", cfg.Scope.Workdir)
	}
	if !strings.Contains(string(got), "  workdir: |-\n    new text\n") {
		t.Fatalf("block scalar was not preserved: %q", got)
	}
}

func TestSetPath_PreservesCRLF(t *testing.T) {
	src := []byte("provider: ollama\r\nmodel: llama\r\n")
	got, err := SetPath(src, "provider", []byte("openai"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	if !strings.Contains(string(got), "\r\n") ||
		strings.Contains(strings.ReplaceAll(string(got), "\r\n", ""), "\n") {
		t.Fatalf("line endings were not preserved: %q", got)
	}
}

func TestSetPath_SequenceIndex(t *testing.T) {
	src := []byte("scope:\n  instructions:\n    - first\n    - second\n")
	got, err := SetPath(src, "scope.instructions[1]", []byte("third"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	if !strings.Contains(string(got), "    - third\n") {
		t.Errorf("sequence item was not replaced: %q", got)
	}
}

func TestSetPath_AppendsSequenceIndex(t *testing.T) {
	src := []byte("permission:\n  rules: []\n")
	got, err := SetPath(src, "permission.rules[0].action", []byte("deny"))
	if err != nil {
		t.Fatalf("SetPath() error = %v", err)
	}
	var cfg Config
	if err := yaml.Unmarshal(got, &cfg); err != nil {
		t.Fatalf("patched YAML is invalid: %v\n%s", err, got)
	}
	if len(cfg.Permission.Rules) != 1 || cfg.Permission.Rules[0].Action != "deny" {
		t.Errorf("rules = %+v, want one deny rule", cfg.Permission.Rules)
	}
}

func TestPatch_ExamplesUnchangedOutsideTarget(t *testing.T) {
	for _, name := range []string{
		"shmorby.yaml", "shmorby.windows.yaml",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("..", "..", "examples", name)
			src, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got, err := SetPath(src, "model", []byte("patch-test-model"))
			if err != nil {
				t.Fatalf("SetPath() error = %v", err)
			}
			before := strings.Split(string(src), "\n")
			after := strings.Split(string(got), "\n")
			if len(before) != len(after) {
				t.Fatalf("line count changed: %d to %d",
					len(before), len(after))
			}
			for i := range before {
				if strings.HasPrefix(before[i], "model:") {
					continue
				}
				if before[i] != after[i] {
					t.Errorf("unrelated line %d changed", i+1)
				}
			}
		})
	}
}

func TestSetPath_RejectsDuplicateKeys(t *testing.T) {
	src := []byte("provider: ollama\nprovider: openai\n")
	if _, err := SetPath(src, "provider", []byte("openai")); err == nil {
		t.Fatal("SetPath() error = nil, want duplicate-key error")
	}
}

func TestSetPath_RejectsAnchoredAncestor(t *testing.T) {
	src := []byte("defaults: &defaults\n  timeout: 10\n")
	if _, err := SetPath(src, "defaults.timeout", []byte("20")); err == nil {
		t.Fatal("SetPath() error = nil, want anchor error")
	}
}

func TestSetPath_RejectsMultiDocument(t *testing.T) {
	src := []byte("provider: ollama\n---\nprovider: openai\n")
	if _, err := SetPath(src, "provider", []byte("openai")); err == nil {
		t.Fatal("SetPath() error = nil, want multi-document error")
	}
}

func TestUnsetPath_RemovesOnlyTarget(t *testing.T) {
	src := []byte("provider: ollama\nmodel: llama\n")
	got, err := UnsetPath(src, "provider")
	if err != nil {
		t.Fatalf("UnsetPath() error = %v", err)
	}
	if string(got) != "model: llama\n" {
		t.Fatalf("UnsetPath() = %q, want model key only", got)
	}
}
