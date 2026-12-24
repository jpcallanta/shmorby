package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestConfigYAML_RoundTrip(t *testing.T) {
	input := `
mcp:
  servers:
    local:
      command: mcp-local
      args: [--stdio]
      env: [TOKEN=value]
    remote:
      args: []
      url: https://mcp.example.com
      headers:
        Authorization: Bearer token
permission:
  rules:
    - match: "echo *"
      action: allow
      reason: safe command
`

	var got Config
	if err := yaml.Unmarshal([]byte(input), &got); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}

	data, err := yaml.Marshal(got)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}

	var roundTrip Config
	if err := yaml.Unmarshal(data, &roundTrip); err != nil {
		t.Fatalf("unmarshal round-trip config: %v", err)
	}
	if !reflect.DeepEqual(roundTrip.MCP.Servers, got.MCP.Servers) {
		t.Errorf("round-trip MCP servers differ")
	}
	if !reflect.DeepEqual(
		roundTrip.Permission.Rules, got.Permission.Rules,
	) {
		t.Errorf("round-trip permission rules differ")
	}
}
