package config

import (
	"reflect"
	"testing"
)

func TestRegistry_CoversEveryLeafConfigPath(t *testing.T) {
	var expected []Key
	collectKeys(reflect.TypeOf(Config{}), "", &expected)
	got := make(map[string]bool)
	for _, key := range Registry() {
		if got[key.Path] {
			t.Errorf("duplicate registry path %q", key.Path)
		}
		got[key.Path] = true
	}
	for _, key := range expected {
		if !got[key.Path] {
			t.Errorf("config path %q missing from registry", key.Path)
		}
	}
	if len(got) != len(expected) {
		t.Errorf("registry paths = %d, config paths = %d",
			len(got), len(expected))
	}
}

func TestRegistry_EveryPathResolvesOnDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	for _, key := range Registry() {
		if _, err := ConfigValue(cfg, key.Path); err != nil {
			t.Errorf("ConfigValue(%q): %v", key.Path, err)
		}
	}
}

func TestSetConfigValue_PermissionRuleIndex(t *testing.T) {
	cfg := DefaultConfig()
	got, err := SetConfigValue(cfg,
		"permission.rules[0].action", []byte("deny"))
	if err != nil {
		t.Fatalf("SetConfigValue() error = %v", err)
	}
	if len(got.Permission.Rules) != 1 ||
		got.Permission.Rules[0].Action != "deny" {
		t.Errorf("rules = %+v, want one deny rule", got.Permission.Rules)
	}
}

func TestSetConfigValue_MCPServer(t *testing.T) {
	cfg := DefaultConfig()
	got, err := SetConfigValue(cfg,
		`mcp.servers["db"].command`, []byte("npx"))
	if err != nil {
		t.Fatalf("SetConfigValue() error = %v", err)
	}
	if got.MCP.Servers["db"].Command != "npx" {
		t.Errorf("command = %q, want npx", got.MCP.Servers["db"].Command)
	}
	key, ok := LookupKey(`mcp.servers["db"].env`)
	if !ok || !key.Secret {
		t.Fatalf("MCP env key = %+v, %v; want secret key", key, ok)
	}
}

func TestSetConfigValue_MapKeyWithDots(t *testing.T) {
	cfg := DefaultConfig()
	got, err := SetConfigValue(cfg,
		`models["gpt-5.6-sol"].context_window`, []byte("128000"))
	if err != nil {
		t.Fatalf("SetConfigValue() error = %v", err)
	}
	if got.Models["gpt-5.6-sol"].ContextWindow != 128000 {
		t.Errorf("context window = %d, want 128000",
			got.Models["gpt-5.6-sol"].ContextWindow)
	}
}
