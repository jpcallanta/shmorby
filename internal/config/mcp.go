package config

// MCPServerConfig defines a single MCP server. Servers run either as
// a subprocess (command) or as a remote streamable HTTP endpoint (url).
// Set exactly one of command or url.
type MCPServerConfig struct {
	Command string            `yaml:"command"`
	Args    []string          `yaml:"args"`
	Env     []string          `yaml:"env,omitempty"`
	URL     string            `yaml:"url"`
	Headers map[string]string `yaml:"headers,omitempty"`
}
