package agent

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"shmorby/internal/config"
	ctxcomp "shmorby/internal/context"
	"shmorby/internal/llm"
	"shmorby/internal/tools"
)

// overriderForTest creates a ConfigOverrider with a minimal config and
// fake components for testing.
func overriderForTest(t *testing.T) *ConfigOverrider {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "test-model"
	cfg.Agent.Default = "operate"
	cfg.Agent.MaxToolIterations = 20
	cfg.Tools.Timeout = 120
	cfg.Tools.Shell.Enabled = true
	cfg.Permission.Shell = "ask"
	cfg.Permission.SSH = "ask"
	cfg.Permission.Sudo = "ask"
	cfg.Permission.AWS = "ask"
	cfg.Permission.Interactive = true
	cfg.TUI.Theme = "catppuccin-mocha"
	cfg.TUI.Glamour.Enabled = true
	cfg.TUI.Logging.DefaultLevel = "info"
	cfg.TUI.Logging.Enabled = true
	cfg.Memory.AutoCapture = true
	cfg.Context.Mode = "auto"
	cfg.Context.Enabled = true
	cfg.Context.Threshold = 0.8
	cfg.Context.OffloadToMemory = true

	var prov llm.Provider = &fakeProvider{name: "ollama"}
	reg := tools.NewRegistry()
	comp := ctxcomp.NewCompressor(ctxcomp.CompressorConfig{}, nil, nil, nil)

	return NewConfigOverrider(
		&cfg, &prov, reg, comp,
	)
}

// TestSet_Provider_Valid verifies provider change updates config and
// the shared provider pointer.
func TestSet_Provider_Valid(t *testing.T) {
	co := overriderForTest(t)
	// Start with openai, switch to ollama (no API key needed).
	var openAIProv llm.Provider = &fakeProvider{name: "openai"}
	*co.provider = openAIProv
	co.cfg.Provider = "openai"
	co.cfg.OpenAI.APIKey = "sk-test" // minimal setup for initial state

	msg, err := co.Set("provider", "ollama")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Provider != "ollama" {
		t.Errorf("cfg.Provider = %q, want %q",
			co.cfg.Provider, "ollama")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation message")
	}
	if co.Provider().Name() != "ollama" {
		t.Errorf("Provider().Name() = %q, want %q",
			co.Provider().Name(), "ollama")
	}
}

// TestSet_Provider_Invalid verifies invalid provider name is rejected.
func TestSet_Provider_Invalid(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("provider", "bogus")
	if err == nil {
		t.Fatal("expected error for invalid provider")
	}
}

// TestSet_Model_String verifies model string is updated.
func TestSet_Model_String(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("model", "gpt-4o")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Model != "gpt-4o" {
		t.Errorf("cfg.Model = %q, want %q", co.cfg.Model, "gpt-4o")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_AgentDefault_Valid verifies agent.default is updated.
func TestSet_AgentDefault_Valid(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("agent.default", "diagnose")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Agent.Default != "diagnose" {
		t.Errorf("Agent.Default = %q, want %q",
			co.cfg.Agent.Default, "diagnose")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_AgentDefault_Invalid verifies invalid agent mode is rejected.
func TestSet_AgentDefault_Invalid(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("agent.default", "bogus")
	if err == nil {
		t.Fatal("expected error for invalid agent mode")
	}
}

// TestSet_MaxToolIterations_Int verifies max_tool_iterations is updated.
func TestSet_MaxToolIterations_Int(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("agent.max_tool_iterations", "50")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Agent.MaxToolIterations != 50 {
		t.Errorf("MaxToolIterations = %d, want 50",
			co.cfg.Agent.MaxToolIterations)
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_MaxToolIterations_OutOfRange verifies out-of-range value.
func TestSet_MaxToolIterations_OutOfRange(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("agent.max_tool_iterations", "200")
	if err == nil {
		t.Fatal("expected error for out-of-range value")
	}
}

// TestSet_ToolsTimeout_Int verifies tools.timeout update.
func TestSet_ToolsTimeout_Int(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("tools.timeout", "300")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Tools.Timeout != 300 {
		t.Errorf("Tools.Timeout = %d, want 300",
			co.cfg.Tools.Timeout)
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_ToolsTimeout_OutOfRange verifies out-of-range timeout.
func TestSet_ToolsTimeout_OutOfRange(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("tools.timeout", "0")
	if err == nil {
		t.Fatal("expected error for out-of-range timeout")
	}
}

// TestSet_ToolEnabled_Bool verifies tool enabled/disabled toggling.
func TestSet_ToolEnabled_Bool(t *testing.T) {
	t.Run("shell_disable", func(t *testing.T) {
		co := overriderForTest(t)
		co.cfg.Tools.Shell.Enabled = true
		msg, err := co.Set("tools.shell.enabled", "false")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if co.cfg.Tools.Shell.Enabled {
			t.Error("expected Shell.Enabled = false")
		}
		if msg == "" {
			t.Error("expected non-empty confirmation")
		}
	})
	t.Run("shell_enable", func(t *testing.T) {
		co := overriderForTest(t)
		co.cfg.Tools.Shell.Enabled = false
		msg, err := co.Set("tools.shell.enabled", "true")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !co.cfg.Tools.Shell.Enabled {
			t.Error("expected Shell.Enabled = true")
		}
		if msg == "" {
			t.Error("expected non-empty confirmation")
		}
	})
}

// TestSet_PermissionLevel_Valid verifies permission level update.
func TestSet_PermissionLevel_Valid(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("permission.shell", "allow")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Permission.Shell != "allow" {
		t.Errorf("Permission.Shell = %q, want %q",
			co.cfg.Permission.Shell, "allow")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_PermissionLevel_Invalid verifies invalid level is rejected.
func TestSet_PermissionLevel_Invalid(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("permission.shell", "maybe")
	if err == nil {
		t.Fatal("expected error for invalid permission level")
	}
}

// TestSet_Interactive_Bool verifies permission.interactive toggle.
func TestSet_Interactive_Bool(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("permission.interactive", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Permission.Interactive {
		t.Error("expected Permission.Interactive = false")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_ContextMode_Valid verifies context.mode update.
func TestSet_ContextMode_Valid(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("context.mode", "conservative")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Context.Mode != "conservative" {
		t.Errorf("Context.Mode = %q, want %q",
			co.cfg.Context.Mode, "conservative")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_ContextMode_Invalid verifies invalid mode is rejected.
func TestSet_ContextMode_Invalid(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("context.mode", "ultra")
	if err == nil {
		t.Fatal("expected error for invalid context mode")
	}
}

// TestSet_TUITheme_Valid verifies tui.theme triggers the theme applier.
func TestSet_TUITheme_Valid(t *testing.T) {
	var applied string
	co := overriderForTest(t)
	co.themeApplier = func(name string) { applied = name }

	msg, err := co.Set("tui.theme", "catppuccin-latte")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.TUI.Theme != "catppuccin-latte" {
		t.Errorf("TUI.Theme = %q, want %q",
			co.cfg.TUI.Theme, "catppuccin-latte")
	}
	if applied != "catppuccin-latte" {
		t.Errorf("themeApplier called with %q, want %q",
			applied, "catppuccin-latte")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_LogLevel_Valid verifies tui.logging.default_level update.
func TestSet_LogLevel_Valid(t *testing.T) {
	var setLevel string
	co := overriderForTest(t)
	co.logLevelSetter = func(level string) { setLevel = level }

	msg, err := co.Set("tui.logging.default_level", "debug")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.TUI.Logging.DefaultLevel != "debug" {
		t.Errorf("Logging.DefaultLevel = %q, want %q",
			co.cfg.TUI.Logging.DefaultLevel, "debug")
	}
	if setLevel != "debug" {
		t.Errorf("logLevelSetter called with %q, want %q",
			setLevel, "debug")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_LogLevel_Invalid verifies invalid log level is rejected.
func TestSet_LogLevel_Invalid(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("tui.logging.default_level", "verbose")
	if err == nil {
		t.Fatal("expected error for invalid log level")
	}
}

// TestSet_Threshold_Float verifies context.threshold update.
func TestSet_Threshold_Float(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("context.threshold", "0.5")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Context.Threshold != 0.5 {
		t.Errorf("Context.Threshold = %f, want 0.5",
			co.cfg.Context.Threshold)
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_Threshold_OutOfRange verifies out-of-range threshold.
func TestSet_Threshold_OutOfRange(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("context.threshold", "1.5")
	if err == nil {
		t.Fatal("expected error for out-of-range threshold")
	}
}

// TestSet_UnknownParam_Error verifies unknown param is rejected.
func TestSet_UnknownParam_Error(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("bogus.value", "1")
	if err == nil {
		t.Fatal("expected error for unknown param")
	}
}

// TestSet_RequiresRestart_Succeeds verifies deferred config keys are accepted.
func TestSet_RequiresRestart_Succeeds(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("ollama.base_url", "http://new-url:11434")
	if err != nil {
		t.Fatalf("Set() error = %v", err)
	}
	if !strings.Contains(msg, "restart to apply") {
		t.Errorf("message = %q, want restart marker", msg)
	}
	if got := co.Config().Ollama.BaseURL; got != "http://new-url:11434" {
		t.Errorf("base URL = %q, want new value", got)
	}
}

// TestSet_OffloadToMemory_Bool verifies offload_to_memory toggle.
func TestSet_OffloadToMemory_Bool(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("context.offload_to_memory", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Context.OffloadToMemory {
		t.Error("expected OffloadToMemory = false")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_GlamourEnabled_Bool verifies tui.glamour.enabled toggle.
func TestSet_GlamourEnabled_Bool(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("tui.glamour.enabled", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.TUI.Glamour.Enabled {
		t.Error("expected Glamour.Enabled = false")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_LogEnabled_Bool verifies tui.logging.enabled toggle.
func TestSet_LogEnabled_Bool(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("tui.logging.enabled", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.TUI.Logging.Enabled {
		t.Error("expected Logging.Enabled = false")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_AutoCapture_Bool verifies memory.auto_capture toggle.
func TestSet_AutoCapture_Bool(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("memory.auto_capture", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Memory.AutoCapture {
		t.Error("expected AutoCapture = false")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_ContextEnabled_Bool verifies context.enabled toggle.
func TestSet_ContextEnabled_Bool(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("context.enabled", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Context.Enabled {
		t.Error("expected Context.Enabled = false")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_AgentShell_String verifies agent.shell update.
func TestSet_AgentShell_String(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("agent.shell", "/bin/zsh")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if co.cfg.Agent.Shell != "/bin/zsh" {
		t.Errorf("Agent.Shell = %q, want %q",
			co.cfg.Agent.Shell, "/bin/zsh")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// TestSet_RequiresRestart_Nested verifies deferred keys accept values.
func TestSet_RequiresRestart_Nested(t *testing.T) {
	tests := []struct {
		param string
		value string
	}{
		{"openai.api_key", "sk-test"},
		{"openai.base_url", "http://localhost"},
		{"openai.platform", "openai"},
		{"openai.auth", "bearer"},
		{"openai.organization", "org-test"},
		{"openai.timeout", "30"},
		{"openrouter.api", "responses"},
		{"openrouter.api_key", "sk-test"},
		{"opencode_zen.api", "responses"},
		{"opencode_zen.api_key", "sk-test"},
		{"opencode_zen.base_url", "http://localhost"},
		{"scope.workdir", "/tmp"},
		{"scope.instructions", "[test]"},
		{"memory.db_path", "/tmp/db"},
		{"memory.max_entries", "500"},
		{"memory.embedding.provider", "openai"},
		{"memory.embedding.dimensions", "64"},
		{"context.summary_model", "gpt-4"},
		{"context.summary_provider", "openai"},
		{"context.fallback_context_window", "16000"},
		{"context.max_tool_output_lines", "100"},
		{"context.max_tool_output_bytes", "10000"},
		{"context.min_messages_to_compress", "10"},
		{"context.max_tool_output_tokens", "2048"},
		{"ledger.enabled", "false"},
	}
	co := overriderForTest(t)
	for _, tc := range tests {
		t.Run(tc.param, func(t *testing.T) {
			msg, err := co.Set(tc.param, tc.value)
			if err != nil {
				t.Fatalf("Set() error = %v", err)
			}
			if !strings.Contains(msg, "restart to apply") {
				t.Errorf("message = %q, want restart marker", msg)
			}
		})
	}
}

// TestOverrideableParams_MatchesRegistry verifies help follows the registry.
func TestOverrideableParams_MatchesRegistry(t *testing.T) {
	co := overriderForTest(t)
	got := make(map[string]bool)
	for _, param := range co.OverrideableParams() {
		if got[param.Key] {
			t.Errorf("duplicate param %q in OverrideableParams", param.Key)
		}
		got[param.Key] = true
	}
	for _, key := range config.Registry() {
		if key.Secret {
			if got[key.Path] {
				t.Errorf("secret key %q is exposed in help", key.Path)
			}
			continue
		}
		if !got[key.Path] {
			t.Errorf("registry key %q missing from help", key.Path)
		}
	}
}

// TestOverrideableParams_ReturnsAll verifies all params are returned.
func TestOverrideableParams_ReturnsAll(t *testing.T) {
	co := overriderForTest(t)
	params := co.OverrideableParams()
	if len(params) == 0 {
		t.Fatal("OverrideableParams returned empty slice")
	}
	if len(params) < 29 {
		t.Errorf("expected at least 29 params, got %d", len(params))
	}
	// Verify each param has key, current, and options.
	for _, p := range params {
		if p.Key == "" {
			t.Error("found param with empty Key")
		}
		if p.ValidOptions == "" {
			t.Errorf("param %q has empty ValidOptions", p.Key)
		}
	}
	// Spot-check specific params.
	checks := map[string]bool{
		"provider": false, "model": false,
		"tools.timeout":    false,
		"permission.shell": false,
		"tui.theme":        false,
		"context.mode":     false,
	}
	for _, p := range params {
		if _, ok := checks[p.Key]; ok {
			checks[p.Key] = true
		}
	}
	for key, found := range checks {
		if !found {
			t.Errorf("missing param %q", key)
		}
	}
}

// TestSet_Permission_AllLevels verifies all permission keys work.
func TestSet_Permission_AllLevels(t *testing.T) {
	keys := []string{
		"permission.shell",
		"permission.ssh",
		"permission.sudo",
		"permission.aws",
		"permission.find",
		"permission.file_read",
		"permission.file_edit",
		"permission.file_write",
		"permission.grep",
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			co := overriderForTest(t)
			msg, err := co.Set(key, "deny")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if msg == "" {
				t.Error("expected non-empty confirmation")
			}
		})
	}
}

// TestParseBool verifies all bool representations.
func TestParseBool(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"true", true}, {"false", false},
		{"yes", true}, {"no", false},
		{"1", true}, {"0", false},
		{"TRUE", true}, {"FALSE", false},
		{"Yes", true}, {"No", false},
	}
	for _, tc := range tests {
		t.Run(tc.input, func(t *testing.T) {
			got, err := parseBool(tc.input)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("parseBool(%q) = %v, want %v",
					tc.input, got, tc.want)
			}
		})
	}
}

// TestParseBool_Invalid verifies invalid bool returns error.
func TestParseBool_Invalid(t *testing.T) {
	_, err := parseBool("maybe")
	if err == nil {
		t.Fatal("expected error for invalid bool")
	}
}

// TestSet_TUIFullscreen verifies tui.fullscreen toggle.
func TestSet_TUIFullscreen(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("tui.fullscreen", "true")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !co.cfg.TUI.Fullscreen {
		t.Error("expected TUI.Fullscreen = true")
	}
	if msg == "" {
		t.Error("expected non-empty confirmation")
	}
}

// Verifies tui.mouse is deferred until restart.
func TestSet_TUIMouse(t *testing.T) {
	co := overriderForTest(t)

	msg, err := co.Set("tui.mouse", "true")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !co.cfg.TUI.Mouse {
		t.Error("expected TUI.Mouse = true")
	}

	if !strings.Contains(msg, "restart to apply") {
		t.Errorf("message = %q, want restart marker", msg)
	}
}

// TestSet_DeferredFamilies verifies deferred configuration families work.
func TestSet_DeferredFamilies(t *testing.T) {
	tests := []struct{ path, value string }{
		{"permission.presets", "[safe]"},
		{"permission.rules", "[{match: '*.txt', action: deny}]"},
		{"tui.nav.follow_mode", "false"},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			co := overriderForTest(t)
			msg, err := co.Set(tc.path, tc.value)
			if err != nil {
				t.Fatalf("Set() error = %v", err)
			}
			if !strings.Contains(msg, "restart to apply") {
				t.Errorf("message = %q, want restart marker", msg)
			}
		})
	}
	if _, ok := config.LookupKey("tui.nav.keybinds.session_new"); ok {
		t.Fatal("nonexistent config key unexpectedly registered")
	}
}

// TestSet_APIKey_SetsCorrectField verifies the apikey is written to
// the correct config field for each provider type.
func TestSet_APIKey_SetsCorrectField(t *testing.T) {
	tests := []struct {
		provider string
		cfgField func(cfg *config.Config) *string
	}{
		{
			"openai",
			func(cfg *config.Config) *string {
				return &cfg.OpenAI.APIKey
			},
		},
		{
			"openrouter",
			func(cfg *config.Config) *string {
				return &cfg.OpenRouter.APIKey
			},
		},
		{
			"opencode_zen",
			func(cfg *config.Config) *string {
				return &cfg.OpencodeZen.APIKey
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Provider = tt.provider
			cfg.Model = "gpt-4o"
			cfg.OpenAI.APIKey = "sk-old"
			cfg.OpenRouter.APIKey = "sk-old"
			cfg.OpencodeZen.APIKey = "sk-old"
			var prov llm.Provider
			co := NewConfigOverrider(&cfg, &prov, nil, nil)
			_, err := co.Set("apikey", "sk-test")
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := *tt.cfgField(&cfg); got != "sk-test" {
				t.Errorf("apikey = %q, want %q", got, "sk-test")
			}
		})
	}
}

// TestSet_APIKey_OllamaError verifies ollama returns an error.
func TestSet_APIKey_OllamaError(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3.2"
	co := NewConfigOverrider(&cfg, nil, nil, nil)
	_, err := co.Set("apikey", "sk-test")
	if err == nil {
		t.Fatal("expected error for ollama")
	}
}

// TestSet_APIKey_UnknownProviderError verifies unknown provider errors.
func TestSet_APIKey_UnknownProviderError(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "unknown"
	cfg.Model = "gpt-4o"
	co := NewConfigOverrider(&cfg, nil, nil, nil)
	_, err := co.Set("apikey", "sk-test")
	if err == nil {
		t.Fatal("expected error for unknown provider")
	}
}

// TestSet_APIKey_RecreatesProvider verifies provider pointer is updated.
func TestSet_APIKey_RecreatesProvider(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"
	cfg.Model = "gpt-4o"
	cfg.OpenAI.APIKey = "sk-test-123"
	var prov llm.Provider
	co := NewConfigOverrider(&cfg, &prov, nil, nil)
	_, err := co.Set("apikey", "sk-test-456")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prov == nil {
		t.Error("provider should not be nil after apikey switch")
	}
}

func TestSet_ProviderRebuild_PreservesSessionID(t *testing.T) {
	tests := []struct {
		name       string
		provider   string
		param      string
		value      string
		sessionID  string
		wantHeader string
	}{
		{
			name:       "api key update",
			provider:   "opencode_zen",
			param:      "apikey",
			value:      "new-key",
			sessionID:  "sess-runtime",
			wantHeader: "sess-runtime",
		},
		{
			name:       "provider switch",
			provider:   "openai",
			param:      "provider",
			value:      "opencode_zen",
			sessionID:  "sess-runtime",
			wantHeader: "sess-runtime",
		},
		{
			name:       "no session id",
			provider:   "opencode_zen",
			param:      "apikey",
			value:      "new-key",
			wantHeader: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Buffered + non-blocking send prevents a retried
			// request from deadlocking the handler goroutine.
			sessionIDs := make(chan string, 2)
			srv := httptest.NewServer(http.HandlerFunc(
				func(w http.ResponseWriter, r *http.Request) {
					select {
					case sessionIDs <- r.Header.Get(
						"X-Opencode-Session",
					):
					default:
					}
					w.Header().Set(
						"Content-Type", "application/json",
					)
					_, _ = w.Write([]byte(`{
						"choices": [{
							"message": {
								"role": "assistant",
								"content": "ok"
							},
							"finish_reason": "stop"
						}]
					}`))
				},
			))
			defer srv.Close()

			cfg := config.DefaultConfig()
			cfg.Provider = tt.provider
			cfg.Model = "test-model"
			cfg.OpenAI.APIKey = "openai-key"
			cfg.OpencodeZen.APIKey = "old-key"
			cfg.OpencodeZen.BaseURL = srv.URL

			var opts []OverriderOption
			if tt.sessionID != "" {
				opts = append(opts, WithSessionID(tt.sessionID))
			}

			var prov llm.Provider
			co := NewConfigOverrider(&cfg, &prov, nil, nil, opts...)
			if _, err := co.Set(tt.param, tt.value); err != nil {
				t.Fatalf("Set: %v", err)
			}

			_, err := prov.Chat(
				context.Background(),
				llm.ChatRequest{
					Messages: []llm.Message{{
						Role:    "user",
						Content: "hello",
					}},
				},
			)
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}

			select {
			case got := <-sessionIDs:
				if got != tt.wantHeader {
					t.Errorf(
						"X-Opencode-Session = %q, want %q",
						got, tt.wantHeader,
					)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for chat request")
			}
		})
	}
}

// TestSetPermission_DefaultCase verifies setPermission returns error
// for unknown permission field names.
func TestSetPermission_DefaultCase(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.setPermission("permission.bogus", "allow")
	if err == nil {
		t.Fatal("expected error for unknown permission field")
	}
}

// TestSetProvider_Message verifies setProvider returns expected message.
func TestSetProvider_Message(t *testing.T) {
	co := overriderForTest(t)
	co.cfg.Provider = "openai"
	co.cfg.OpenAI.APIKey = "sk-test"
	var openAIProv llm.Provider = &fakeProvider{name: "openai"}
	*co.provider = openAIProv

	msg, err := co.Set("provider", "ollama")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(msg, "provider set to") {
		t.Errorf("want confirmation in message, got %q", msg)
	}
}

// TestSetModel_Message verifies setModel returns expected message.
func TestSetModel_Message(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("model", "gpt-4o")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(msg, "model set to") {
		t.Errorf("want confirmation in message, got %q", msg)
	}
}

// TestSetToolEnabled_Message verifies setToolEnabled returns expected message.
func TestSetToolEnabled_Message(t *testing.T) {
	co := overriderForTest(t)
	msg, err := co.Set("tools.shell.enabled", "false")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(msg, "tools.shell.enabled set to") {
		t.Errorf("want confirmation in message, got %q", msg)
	}
}

// TestSet_UnknownNestedConfigPath verifies unknown nested paths are rejected.
func TestSet_UnknownNestedConfigPath(t *testing.T) {
	co := overriderForTest(t)
	_, err := co.Set("context.bogus", "value")
	if err == nil {
		t.Fatal("expected error for unknown config path")
	}
}

func TestConfigOverrider_SetMany_AppliesProviderAndModel(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	co := NewConfigOverrider(&cfg, &provider, nil, nil)

	msg, err := co.SetMany(
		[]string{"provider", "model"},
		[]string{"ollama", "llama3.2"}, SetOptions{},
	)
	if err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if cfg.Model != "llama3.2" {
		t.Errorf("want llama3.2, got %q", cfg.Model)
	}
	if provider.Name() != "ollama" {
		t.Errorf("want ollama provider, got %q", provider.Name())
	}
	if strings.Contains(msg, "NOT saved") {
		t.Errorf("unexpected missing-writer warning: %q", msg)
	}
}

func TestConfigOverrider_SetMany_AppliesReasoningEffort(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"
	cfg.Model = "gpt-6.2-sol"
	cfg.OpenAI.APIKey = "test-key"
	var provider llm.Provider = &fakeProvider{name: "openai"}
	var writes []string
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			path string, _ []byte, _ bool, _ string, _ bool,
		) (string, error) {
			writes = append(writes, path)
			return "/tmp/config.yaml", nil
		}),
	)
	path := `models["gpt-6.2-sol"].reasoning_effort`

	_, err := co.SetMany(
		[]string{"provider", "model", path},
		[]string{"openai", "gpt-6.2-sol", "high"}, SetOptions{},
	)
	if err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if got := cfg.Models["gpt-6.2-sol"].ReasoningEffort; got != "high" {
		t.Errorf("want high, got %q", got)
	}
	if len(writes) != 1 || writes[0] != path {
		t.Errorf("want changed reasoning path persisted, got %v", writes)
	}
}

func TestConfigOverrider_SetReasoningEffort_AppliesLive(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"
	cfg.Model = "gpt-6-luna"
	cfg.OpenAI.APIKey = "test-key"
	var provider llm.Provider = &fakeProvider{name: "openai"}
	var mutation ConfigMutation
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigMutationObservers(func(m ConfigMutation) error {
			mutation = m
			return nil
		}, nil),
	)
	path := `models["gpt-6-luna"].reasoning_effort`

	if _, err := co.Set(path, "high"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := cfg.Models["gpt-6-luna"].ReasoningEffort; got != "high" {
		t.Errorf("want high, got %q", got)
	}
	if mutation.Apply != "live" {
		t.Errorf("want live audit status, got %q", mutation.Apply)
	}

	if _, err := co.Unset(path); err != nil {
		t.Fatalf("Unset: %v", err)
	}
	if cfg.Models["gpt-6-luna"].ReasoningEffort != "" {
		t.Errorf("reasoning override was not cleared: %+v", cfg.Models)
	}
	if mutation.Apply != "live" {
		t.Errorf("want live unset audit status, got %q", mutation.Apply)
	}
}

func TestConfigOverrider_SetMany_ProviderBuildFails_KeepsOldProvider(
	t *testing.T,
) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	co := NewConfigOverrider(&cfg, &provider, nil, nil)

	_, err := co.SetMany(
		[]string{"provider", "model"},
		[]string{"openai", "gpt-4o"},
		SetOptions{SessionOnly: true},
	)
	if err == nil {
		t.Fatal("expected provider build error")
	}
	if cfg.Provider != "ollama" || cfg.Model != "llama3" {
		t.Errorf("config changed after provider build failure: %+v", cfg)
	}
	if provider.Name() != "ollama" {
		t.Errorf("want old provider, got %q", provider.Name())
	}
}

func TestConfigOverrider_SetMany_InvalidReasoning_LeavesConfig(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "openai"
	cfg.Model = "gpt-6-luna"
	cfg.OpenAI.APIKey = "test-key"
	var provider llm.Provider = &fakeProvider{name: "openai"}
	co := NewConfigOverrider(&cfg, &provider, nil, nil)

	_, err := co.SetMany(
		[]string{"provider", "model", `models["gpt-6-luna"].reasoning_effort`},
		[]string{"openai", "gpt-6-luna", "extreme"},
		SetOptions{SessionOnly: true},
	)
	if err == nil {
		t.Fatal("expected invalid effort error")
	}
	if cfg.Model != "gpt-6-luna" || cfg.Models != nil {
		t.Errorf("config changed after validation failure: %+v", cfg.Models)
	}
	if provider.Name() != "openai" {
		t.Errorf("provider changed after validation failure: %q", provider.Name())
	}
}

func TestConfigOverrider_SetMany_PersistsChangedKeys(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	var writes []string
	metaUpdates := 0
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			path string, _ []byte, _ bool, _ string, _ bool,
		) (string, error) {
			writes = append(writes, path)
			return "/tmp/shmorby.yaml", nil
		}),
		WithSessionMetaUpdater(func() { metaUpdates++ }),
	)

	msg, err := co.SetMany(
		[]string{"provider", "model"},
		[]string{"ollama", "llama3.2"}, SetOptions{},
	)
	if err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if len(writes) != 1 || writes[0] != "model" {
		t.Errorf("want changed model written, got %v", writes)
	}
	if metaUpdates != 1 {
		t.Errorf("want one metadata update, got %d", metaUpdates)
	}
	if !strings.Contains(msg, "saved to /tmp/shmorby.yaml") {
		t.Errorf("want saved confirmation, got %q", msg)
	}
}

func TestConfigOverrider_SetMany_UnsetsReasoningDefault(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	cfg.Models = map[string]config.ModelOverride{
		"llama3": {ReasoningEffort: "high"},
	}
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	co := NewConfigOverrider(&cfg, &provider, nil, nil)

	_, err := co.SetMany(
		[]string{"provider", "model", `models["llama3"].reasoning_effort`},
		[]string{"ollama", "llama3", ""},
		SetOptions{SessionOnly: true},
	)
	if err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if cfg.Models["llama3"].ReasoningEffort != "" {
		t.Errorf("reasoning override was not removed: %+v", cfg.Models)
	}
}

func TestConfigOverrider_SetMany_Unchanged_SkipsWritesAndMetadata(
	t *testing.T,
) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	cfg.Models = map[string]config.ModelOverride{
		"llama3": {ReasoningEffort: ""},
	}
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	writes, updates := 0, 0
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			string, []byte, bool, string, bool,
		) (string, error) {
			writes++
			return "/tmp/config.yaml", nil
		}),
		WithSessionMetaUpdater(func() { updates++ }),
	)

	_, err := co.SetMany(
		[]string{"provider", "model", `models["llama3"].reasoning_effort`},
		[]string{"ollama", "llama3", ""}, SetOptions{},
	)
	if !errors.Is(err, ErrModelSelectionUnchanged) {
		t.Errorf("want unchanged sentinel, got %v", err)
	}
	if writes != 0 || updates != 0 {
		t.Errorf("want no writes or metadata updates, got %d and %d",
			writes, updates)
	}
}

func TestConfigOverrider_SetMany_WritePreflightFailure_NoMutation(
	t *testing.T,
) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	writes := 0
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			string, []byte, bool, string, bool,
		) (string, error) {
			writes++
			return "/tmp/config.yaml", nil
		}),
		WithConfigWriteCheck(func(
			string, []byte, string, bool,
		) error {
			return errors.New("stale config")
		}),
	)

	_, err := co.SetMany(
		[]string{"provider", "model"},
		[]string{"ollama", "llama3.2"}, SetOptions{},
	)
	if err == nil {
		t.Fatal("expected preflight error")
	}
	if cfg.Model != "llama3" || provider.Name() != "ollama" || writes != 0 {
		t.Errorf("preflight changed live state or wrote config: %q, %q, %d",
			cfg.Model, provider.Name(), writes)
	}
}

func TestConfigOverrider_SetMany_UnsetPreflightFailure_NoMutation(
	t *testing.T,
) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	cfg.Models = map[string]config.ModelOverride{
		"llama3": {ReasoningEffort: "high"},
	}
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	writes := 0
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			string, []byte, bool, string, bool,
		) (string, error) {
			writes++
			return "/tmp/config.yaml", nil
		}),
		WithConfigUnsetter(func(
			string, string, bool,
		) (bool, string, error) {
			return true, "/tmp/config.yaml", nil
		}),
		WithConfigUnsetCheck(func(string, string, bool) error {
			return errors.New("stale config")
		}),
	)

	_, err := co.SetMany(
		[]string{"provider", "model", `models["llama3"].reasoning_effort`},
		[]string{"ollama", "llama3", ""}, SetOptions{},
	)
	if err == nil {
		t.Fatal("expected unset preflight error")
	}
	if cfg.Models["llama3"].ReasoningEffort != "high" || writes != 0 {
		t.Errorf("preflight changed config or wrote file: %+v, %d",
			cfg.Models, writes)
	}
}

func TestConfigOverrider_SetMany_RejectsDuplicateAndUnsupportedPaths(
	t *testing.T,
) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	co := NewConfigOverrider(&cfg, &provider, nil, nil)
	for _, tc := range []struct {
		name   string
		paths  []string
		values []string
	}{
		{
			name:   "duplicate",
			paths:  []string{"provider", "provider"},
			values: []string{"ollama", "ollama"},
		},
		{
			name:   "unsupported",
			paths:  []string{"provider", "agent.default"},
			values: []string{"ollama", "chat"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := co.SetMany(
				tc.paths, tc.values, SetOptions{SessionOnly: true},
			); err == nil {
				t.Fatal("expected path error")
			}
		})
	}
}

func TestConfigOverrider_SetMany_WriterOnly_UnsetUsesEmptyValueFallback(
	t *testing.T,
) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	cfg.Models = map[string]config.ModelOverride{
		"llama3": {ReasoningEffort: "high"},
	}
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	writes := 0
	writePath := ""
	var writeValue []byte
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			path string, value []byte, _ bool, _ string, _ bool,
		) (string, error) {
			writes++
			writePath, writeValue = path, value
			return "/tmp/config.yaml", nil
		}),
	)

	msg, err := co.SetMany(
		[]string{"provider", "model", `models["llama3"].reasoning_effort`},
		[]string{"ollama", "llama3", ""}, SetOptions{},
	)
	if err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if !strings.Contains(msg, "saved to /tmp/config.yaml") {
		t.Errorf("want saved confirmation, got %q", msg)
	}
	if writes != 1 ||
		writePath != `models["llama3"].reasoning_effort` ||
		string(writeValue) != `""` {
		t.Errorf("want empty value fallback for %s, got %d writes %s %q",
			`models["llama3"].reasoning_effort`, writes, writePath,
			writeValue)
	}
	if cfg.Models["llama3"].ReasoningEffort != "" {
		t.Errorf("live reasoning value was not cleared: %+v", cfg.Models)
	}
}

func TestConfigOverrider_SetMany_WriteFailure_KeepsLiveValues(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Provider = "ollama"
	cfg.Model = "llama3"
	var provider llm.Provider = &fakeProvider{name: "ollama"}
	co := NewConfigOverrider(
		&cfg, &provider, nil, nil,
		WithConfigWriter(func(
			string, []byte, bool, string, bool,
		) (string, error) {
			return "", errors.New("disk full")
		}),
	)

	msg, err := co.SetMany(
		[]string{"provider", "model"},
		[]string{"ollama", "llama3.2"}, SetOptions{},
	)
	if err != nil {
		t.Fatalf("SetMany: %v", err)
	}
	if cfg.Model != "llama3.2" || provider.Name() != "ollama" {
		t.Errorf("live selection not applied: model=%q provider=%q",
			cfg.Model, provider.Name())
	}
	if !strings.Contains(msg, "applied; NOT saved: disk full") {
		t.Errorf("want persistence failure, got %q", msg)
	}
}
