package config

import (
	"bytes"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ValueKind describes the syntax accepted by a configuration key.
type ValueKind int

const (
	KindString ValueKind = iota
	KindBool
	KindInt
	KindFloat
	KindStringList
	KindEnum
	KindYAML
)

// Key describes one configuration path accepted by the runtime setters.
type Key struct {
	Path    string
	Kind    ValueKind
	Enum    []string
	Min     float64
	Max     float64
	MinSet  bool
	MaxSet  bool
	Secret  bool
	Restart bool
}

var restartKeys = keySet(
	"ollama.base_url", "openai.api", "openai.api_key",
	"openai.api_key_env", "openai.base_url", "openai.platform",
	"openai.auth", "openai.organization", "openai.reasoning_effort",
	"openai.timeout", "openrouter.api", "openrouter.api_key",
	"opencode_zen.api", "opencode_zen.api_key",
	"opencode_zen.base_url", "scope.workdir", "scope.instructions",
	"tools.subtask_timeout", "tools.sudo.auth",
	"tools.sudo.password_file", "tools.sudo.askpass",
	"tools.websearch.enabled", "tools.websearch.engine",
	"tools.websearch.base_url", "tools.websearch.exa_api_key",
	"tools.webfetch.enabled", "permission.mcp", "permission.task",
	"permission.presets", "permission.rules", "models",
	"tui.mouse", "tui.theme_files", "tui.nav.follow_mode",
	"tui.nav.scroll_lines_per_tick",
	"tui.nav.scroll_acceleration.enabled", "tui.nav.history_size",
	"tui.nav.references", "tui.logging.max_entries",
	"tui.logging.display_limit", "tui.logging.collapse",
	"tui.logging.collapse_threshold", "tui.status_model",
	"tui.status_provider", "memory.enabled", "memory.db_path",
	"memory.max_entries", "memory.context_budget",
	"memory.embedding.provider", "memory.embedding.model",
	"memory.embedding.base_url", "memory.embedding.dimensions",
	"context.max_tool_output_tokens", "context.max_tool_output_lines",
	"context.max_tool_output_bytes", "context.summary_model",
	"context.summary_provider", "context.min_messages_to_compress",
	"context.fallback_context_window", "session.enabled",
	"session.db_path", "session.retention_days", "session.max_sessions",
	"mcp.servers", "audit.enabled", "audit.db_path", "audit.delivery",
	"audit.output_capture_max_bytes", "audit.retention_days",
	"audit.async_buffer_size", "ledger.enabled", "ledger.context_budget",
	"code.workdir", "code.allowed_patterns", "code.blocked_patterns",
)

var liveKeys = keySet(
	"provider", "model", "agent.default", "agent.max_tool_iterations",
	"agent.shell", "tools.timeout", "tools.shell.enabled",
	"tools.sudo.enabled", "tools.aws.enabled", "permission.shell",
	"permission.ssh", "permission.sudo", "permission.aws",
	"permission.find", "permission.file_read", "permission.file_edit",
	"permission.file_write", "permission.grep", "permission.interactive",
	"tui.fullscreen", "tui.theme", "tui.glamour.enabled",
	"tui.logging.default_level", "tui.logging.enabled",
	"memory.auto_capture", "context.mode", "context.enabled",
	"context.threshold", "context.offload_to_memory",
)

var secretKeys = keySet(
	"openai.api_key", "openrouter.api_key", "opencode_zen.api_key",
	"tools.websearch.exa_api_key", "tools.sudo.password_file",
	"mcp.servers",
)

var numericBounds = map[string]struct {
	min, max       float64
	minSet, maxSet bool
}{
	"agent.max_tool_iterations": {min: 1, max: 100, minSet: true, maxSet: true},
	"tools.timeout":             {min: 1, max: 3600, minSet: true, maxSet: true},
	"context.threshold":         {min: 0, max: 1, minSet: true, maxSet: true},
}

var enumValues = map[string][]string{
	"provider":                  {"ollama", "openai", "openrouter", "opencode_zen"},
	"agent.default":             {"operate", "diagnose", "chat", "code"},
	"openai.platform":           {"openai", "azure"},
	"openai.auth":               {"bearer", "api_key"},
	"tools.sudo.auth":           {"passwordless", "prompt", "file", "askpass"},
	"permission.shell":          {"allow", "ask", "deny"},
	"permission.ssh":            {"allow", "ask", "deny"},
	"permission.sudo":           {"allow", "ask", "deny"},
	"permission.aws":            {"allow", "ask", "deny"},
	"permission.mcp":            {"allow", "ask", "deny"},
	"permission.task":           {"allow", "ask", "deny"},
	"permission.find":           {"allow", "ask", "deny"},
	"permission.file_read":      {"allow", "ask", "deny"},
	"permission.file_edit":      {"allow", "ask", "deny"},
	"permission.file_write":     {"allow", "ask", "deny"},
	"permission.grep":           {"allow", "ask", "deny"},
	"context.mode":              {"auto", "aggressive", "conservative", "off"},
	"audit.delivery":            {"best_effort", "required"},
	"tui.logging.default_level": {"debug", "info", "warn", "error"},
}

var registryPaths = []string{
	"provider", "model", "ollama.base_url", "openrouter.api",
	"openrouter.api_key", "opencode_zen.api", "opencode_zen.api_key",
	"opencode_zen.base_url", "openai.api", "openai.api_key",
	"openai.api_key_env", "openai.base_url", "openai.platform",
	"openai.auth", "openai.organization", "openai.reasoning_effort",
	"openai.timeout", "scope.workdir", "scope.instructions",
	"agent.default", "agent.max_tool_iterations", "agent.shell",
	"tools.timeout", "tools.subtask_timeout", "tools.shell.enabled",
	"tools.sudo.enabled", "tools.sudo.auth", "tools.sudo.password_file",
	"tools.sudo.askpass", "tools.aws.enabled", "tools.websearch.enabled",
	"tools.websearch.engine", "tools.websearch.base_url",
	"tools.websearch.exa_api_key", "tools.webfetch.enabled",
	"permission.shell", "permission.ssh", "permission.sudo",
	"permission.aws", "permission.mcp", "permission.task",
	"permission.find", "permission.file_read", "permission.file_edit",
	"permission.file_write", "permission.grep", "permission.interactive",
	"permission.presets", "permission.rules", "models",
	"tui.fullscreen", "tui.mouse", "tui.theme", "tui.theme_files",
	"tui.glamour.enabled", "tui.nav.follow_mode",
	"tui.nav.scroll_lines_per_tick",
	"tui.nav.scroll_acceleration.enabled", "tui.nav.history_size",
	"tui.nav.references", "tui.logging.enabled",
	"tui.logging.default_level", "tui.logging.max_entries",
	"tui.logging.display_limit", "tui.logging.collapse",
	"tui.logging.collapse_threshold", "tui.status_model",
	"tui.status_provider", "memory.enabled", "memory.db_path",
	"memory.max_entries", "memory.auto_capture", "memory.context_budget",
	"memory.embedding.provider", "memory.embedding.model",
	"memory.embedding.base_url", "memory.embedding.dimensions",
	"context.enabled", "context.mode", "context.threshold",
	"context.max_tool_output_tokens", "context.max_tool_output_lines",
	"context.max_tool_output_bytes", "context.summary_model",
	"context.summary_provider", "context.offload_to_memory",
	"context.min_messages_to_compress", "context.fallback_context_window",
	"session.enabled", "session.db_path", "session.retention_days",
	"session.max_sessions", "mcp.servers", "audit.enabled",
	"audit.db_path", "audit.delivery", "audit.output_capture_max_bytes",
	"audit.retention_days", "audit.async_buffer_size", "ledger.enabled",
	"ledger.context_budget", "code.workdir", "code.allowed_patterns",
	"code.blocked_patterns",
}

// Registry returns a copy of the canonical configuration key registry.
func Registry() []Key {
	keys := make([]Key, 0, len(registryPaths))
	for _, path := range registryPaths {
		kind, ok := staticPathKind(path)
		if !ok {
			continue
		}
		key := Key{
			Path: path, Kind: kind,
			Restart: !liveKeys[path] || restartKeys[path],
			Secret:  secretKeys[path],
		}
		if bounds, ok := numericBounds[path]; ok {
			key.Min, key.Max = bounds.min, bounds.max
			key.MinSet, key.MaxSet = bounds.minSet, bounds.maxSet
		}
		if options := enumValues[path]; len(options) > 0 {
			key.Kind = KindEnum
			key.Enum = append([]string(nil), options...)
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].Path < keys[j].Path
	})
	return keys
}

func staticPathKind(path string) (ValueKind, bool) {
	t := reflect.TypeOf(Config{})
	for _, part := range strings.Split(path, ".") {
		field, ok := structFieldByYAMLName(t, part)
		if !ok {
			return KindString, false
		}
		t = field.Type
	}
	return valueKind(t), true
}

// LookupKey resolves a registered static key.
func LookupKey(path string) (Key, bool) {
	for _, key := range Registry() {
		if key.Path == path {
			return key, true
		}
	}
	parts, err := parseConfigPath(path)
	if err != nil {
		return Key{}, false
	}
	var current reflect.Type
	deferred := true
	switch {
	case len(parts) >= 2 && parts[0].key == "models" && !parts[1].array:
		current = reflect.TypeOf(ModelOverride{})
		parts = parts[2:]
	case len(parts) >= 3 && parts[0].key == "mcp" &&
		parts[1].key == "servers" && !parts[2].array:
		current = reflect.TypeOf(MCPServerConfig{})
		parts = parts[3:]
	case len(parts) >= 3 && parts[0].key == "permission" &&
		parts[1].key == "rules" && parts[2].array:
		current = reflect.TypeOf(PermissionRule{})
		parts = parts[3:]
	default:
		return Key{}, false
	}
	key := Key{Path: path, Kind: KindYAML, Restart: deferred}
	if len(parts) == 0 {
		key.Secret = strings.HasPrefix(path, "mcp.servers")
		return key, true
	}
	secret := false
	for _, part := range parts {
		for current.Kind() == reflect.Pointer {
			current = current.Elem()
		}
		switch current.Kind() {
		case reflect.Struct:
			if part.array {
				return Key{}, false
			}
			field, ok := structFieldByYAMLName(current, part.key)
			if !ok {
				return Key{}, false
			}
			current = field.Type
			if part.key == "env" || part.key == "headers" {
				secret = true
			}
		case reflect.Map:
			if part.array {
				return Key{}, false
			}
			current = current.Elem()
			secret = true
		case reflect.Slice, reflect.Array:
			if !part.array {
				return Key{}, false
			}
			current = current.Elem()
		default:
			return Key{}, false
		}
	}
	key.Kind = valueKind(current)
	key.Secret = secret
	return key, true
}

// ConfigValue returns the value at a registered dotted configuration path.
func ConfigValue(cfg Config, path string) (any, error) {
	values := ConfigValues(cfg, []string{path})
	if value, exists := values[path]; exists {
		return value, nil
	}
	return nil, fmt.Errorf("unknown config path %q", path)
}

// DefaultValue returns the YAML-encoded default for a registered config path.
func DefaultValue(path string) ([]byte, bool, error) {
	value, err := ConfigValue(DefaultConfig(), path)
	if err != nil {
		return nil, false, nil
	}
	data, err := yaml.Marshal(value)
	if err != nil {
		return nil, false, fmt.Errorf("encode default value: %w", err)
	}
	return bytes.TrimSpace(data), true, nil
}

// SetConfigValue applies a YAML value to a copy of cfg.
func SetConfigValue(cfg Config, path string, value []byte) (Config, error) {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return Config{}, fmt.Errorf("marshal config: %w", err)
	}
	patched, err := SetPath(data, path, value)
	if err != nil {
		return Config{}, err
	}
	var result Config
	if err := yaml.Unmarshal(patched, &result); err != nil {
		return Config{}, fmt.Errorf("decode updated config: %w", err)
	}
	return result, nil
}

// UnsetConfigValue removes a YAML path from a copy of cfg.
func UnsetConfigValue(cfg Config, path string) (Config, error) {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return Config{}, fmt.Errorf("marshal config: %w", err)
	}
	patched, err := UnsetPath(data, path)
	if err != nil {
		return Config{}, err
	}
	var result Config
	if err := yaml.Unmarshal(patched, &result); err != nil {
		return Config{}, fmt.Errorf("decode updated config: %w", err)
	}
	return result, nil
}

// ValidateConfig validates a fully merged configuration.
func ValidateConfig(cfg Config) error {
	return validateConfig(cfg)
}

// ValidateConfigMutation fills missing required defaults in partial configs
// used by embedders before checking a proposed runtime change.
func ValidateConfigMutation(cfg Config, path string) error {
	defaults := DefaultConfig()
	if cfg.Provider == "" && path != "provider" {
		cfg.Provider = defaults.Provider
	}
	if cfg.Agent.Default == "" && path != "agent.default" {
		cfg.Agent.Default = defaults.Agent.Default
	}
	if cfg.Agent.MaxToolIterations == 0 &&
		path != "agent.max_tool_iterations" {
		cfg.Agent.MaxToolIterations = defaults.Agent.MaxToolIterations
	}
	if cfg.Permission.Shell == "" && path != "permission.shell" {
		cfg.Permission.Shell = defaults.Permission.Shell
	}
	if cfg.Permission.SSH == "" && path != "permission.ssh" {
		cfg.Permission.SSH = defaults.Permission.SSH
	}
	if cfg.Permission.Sudo == "" && path != "permission.sudo" {
		cfg.Permission.Sudo = defaults.Permission.Sudo
	}
	if cfg.Permission.AWS == "" && path != "permission.aws" {
		cfg.Permission.AWS = defaults.Permission.AWS
	}
	if cfg.Permission.MCP == "" && path != "permission.mcp" {
		cfg.Permission.MCP = defaults.Permission.MCP
	}
	if cfg.Permission.Task == "" && path != "permission.task" {
		cfg.Permission.Task = defaults.Permission.Task
	}
	if cfg.Permission.Find == "" && path != "permission.find" {
		cfg.Permission.Find = defaults.Permission.Find
	}
	if cfg.Permission.FileRead == "" && path != "permission.file_read" {
		cfg.Permission.FileRead = defaults.Permission.FileRead
	}
	if cfg.Permission.FileEdit == "" && path != "permission.file_edit" {
		cfg.Permission.FileEdit = defaults.Permission.FileEdit
	}
	if cfg.Permission.FileWrite == "" && path != "permission.file_write" {
		cfg.Permission.FileWrite = defaults.Permission.FileWrite
	}
	if cfg.Permission.Grep == "" && path != "permission.grep" {
		cfg.Permission.Grep = defaults.Permission.Grep
	}
	if cfg.Context.Mode == "" && path != "context.mode" {
		cfg.Context.Mode = defaults.Context.Mode
	}
	return validateConfig(cfg)
}

func collectKeys(t reflect.Type, prefix string, keys *[]Key) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		name := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		ft := field.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		switch ft.Kind() {
		case reflect.Struct:
			collectKeys(ft, path, keys)
		case reflect.Map:
			*keys = append(*keys, Key{Path: path, Kind: KindYAML})
		case reflect.Slice, reflect.Array:
			kind := KindYAML
			if ft.Elem().Kind() == reflect.String {
				kind = KindStringList
			}
			*keys = append(*keys, Key{Path: path, Kind: kind})
		default:
			kind := KindString
			switch ft.Kind() {
			case reflect.Bool:
				kind = KindBool
			case reflect.Int, reflect.Int8, reflect.Int16,
				reflect.Int32, reflect.Int64:
				kind = KindInt
			case reflect.Float32, reflect.Float64:
				kind = KindFloat
			}
			*keys = append(*keys, Key{Path: path, Kind: kind})
		}
	}
}

func structFieldByYAMLName(t reflect.Type, name string) (reflect.StructField, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return reflect.StructField{}, false
	}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		fieldName := strings.Split(field.Tag.Get("yaml"), ",")[0]
		if fieldName == name {
			return field, true
		}
	}
	return reflect.StructField{}, false
}

func valueKind(t reflect.Type) ValueKind {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool:
		return KindBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32,
		reflect.Int64:
		return KindInt
	case reflect.Float32, reflect.Float64:
		return KindFloat
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.String {
			return KindStringList
		}
		return KindYAML
	}
	if t.Kind() == reflect.Map || t.Kind() == reflect.Struct {
		return KindYAML
	}
	return KindString
}

func keySet(values ...string) map[string]bool {
	result := make(map[string]bool, len(values))
	for _, value := range values {
		result[value] = true
	}
	return result
}
