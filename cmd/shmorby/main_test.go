package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"shmorby/internal/audit"
	"shmorby/internal/config"
	"shmorby/internal/execution"
	"shmorby/internal/health"
	"shmorby/internal/ledger"
	"shmorby/internal/session"
)

// Tests that --help output contains all expected sections.
func TestHelpOutput_AllSections(t *testing.T) {
	buf := new(bytes.Buffer)
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs([]string{"--help"})

	err := rootCmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()

	sections := []string{
		"shmorby",
		"Flags:",
		"Config file",
		"Slash commands",
		"Quick start",
	}
	for _, s := range sections {
		if !strings.Contains(output, s) {
			t.Errorf("--help missing section %q", s)
		}
	}
}

// Tests that --help lists all flags.
func TestHelpOutput_AllFlags(t *testing.T) {
	buf := new(bytes.Buffer)
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs([]string{"--help"})

	err := rootCmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	flags := []string{
		"--validate", "--provider", "--model", "--config",
		"--scope-file", "--agent", "--system-prompt-file",
		"--no-tui", "--log-level", "--version",
	}
	for _, f := range flags {
		if !strings.Contains(output, f) {
			t.Errorf("--help missing flag %q", f)
		}
	}
}

// Tests that --help lists all slash commands including /tui.
func TestHelpOutput_AllSlashCommands(t *testing.T) {
	buf := new(bytes.Buffer)
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs([]string{"--help"})

	err := rootCmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	commands := []string{
		"/help", "/quit", "/reset", "/model", "/agent",
		"/scope", "/memory", "/context", "/log", "/tui",
	}
	for _, cmd := range commands {
		if !strings.Contains(output, cmd) {
			t.Errorf("--help missing slash command %q", cmd)
		}
	}
}

// Tests that --help has correct default values.
func TestHelpOutput_Defaults(t *testing.T) {
	buf := new(bytes.Buffer)
	rootCmd.SetOut(buf)
	rootCmd.SetErr(buf)
	rootCmd.SetArgs([]string{"--help"})

	err := rootCmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	output := buf.String()
	defaults := []string{
		`default "ollama"`,
		`default "llama3.2"`,
		`default "operate"`,
		`default "info"`,
	}
	for _, d := range defaults {
		if !strings.Contains(output, d) {
			t.Errorf("--help missing default %q", d)
		}
	}
}

func TestDoctorCommand_ConfigFlag(t *testing.T) {
	flag := rootCmd.PersistentFlags().Lookup("config")
	if flag == nil {
		t.Fatal("doctor command is missing --config")
	}

	oldConfig := configFile
	oldFlag := flag.Value.String()
	t.Cleanup(func() {
		_ = rootCmd.PersistentFlags().Set("config", oldFlag)
		configFile = oldConfig
	})

	if err := rootCmd.PersistentFlags().Set(
		"config", "examples/shmorby.yaml",
	); err != nil {
		t.Fatalf("set --config: %v", err)
	}
	if got := doctorConfigPath(); got != "examples/shmorby.yaml" {
		t.Errorf("doctorConfigPath: want examples/shmorby.yaml, got %q", got)
	}
}

func TestCheckConfig_RealSchemaWiring(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shmorby.yaml")
	content := "provider: ollama\nunknown_option: true\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	res := health.CheckConfig(context.Background(), health.ProviderInfo{
		ConfigFilePath:      path,
		ConfigValidator:     config.ValidateFile,
		ConfigMissingFields: config.MissingConfigFields,
	})
	if res.Status != "degraded" {
		t.Fatalf("want degraded, got %q (%s)", res.Status, res.Details)
	}
	if strings.Contains(res.Details, "\n") {
		t.Errorf("want single-line details, got %q", res.Details)
	}
	if !strings.Contains(res.Details, "unknown key") {
		t.Errorf("want schema error in %q", res.Details)
	}
}

func TestCheckConfig_RealMissingFieldsWiring(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "shmorby.yaml")
	content := "provider: ollama\nmodel: llama3.2\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	res := health.CheckConfig(context.Background(), health.ProviderInfo{
		ConfigFilePath:      path,
		ConfigValidator:     config.ValidateFile,
		ConfigMissingFields: config.MissingConfigFields,
	})
	if res.Status != "ok" {
		t.Fatalf("want ok, got %q (%s)", res.Status, res.Details)
	}
	if !strings.Contains(res.Details, "missing config fields") {
		t.Errorf("want missing fields info in %q", res.Details)
	}
	if !strings.Contains(res.Details, "shmorby config migrate") {
		t.Errorf("want migrate hint in %q", res.Details)
	}
}

// TestRootCmd_ValidateFlag_ValidConfig_ExitsZero checks that --validate with
// valid config exits successfully.
func TestRootCmd_ValidateFlag_ValidConfig_ExitsZero(t *testing.T) {
	rootCmd.InitDefaultHelpFlag()
	rootCmd.Flags().Set("help", "false")
	rootCmd.SetArgs([]string{"--validate"})

	err := rootCmd.Execute()
	if err != nil {
		t.Fatalf("expected no error for valid config, got: %v", err)
	}
}

// Checks that tilde-prefixed workdir is expanded to the user's home
// directory instead of creating a literal ~/ directory in CWD.
func TestRootCmd_WorkdirTildeExpansion(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Pre-create log dir so xdg.UserDataDir()/shmorby.log doesn't fail.
	logDir := filepath.Join(home, ".local", "share", "shmorby")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir log dir: %v", err)
	}

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "shmorby.yaml")
	workdirRel := "test-shmorby-expand-" + t.Name()
	cfgContent := fmt.Sprintf(
		"memory:\n  enabled: false\nscope:\n  workdir: \"~/%s\"\n",
		workdirRel)
	if err := os.WriteFile(cfgPath, []byte(cfgContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	expectedDir := filepath.Join(home, workdirRel)
	literalDir := filepath.Join("~", workdirRel)

	// Redirect stdin to /dev/null so REPL exits immediately.
	oldStdin := os.Stdin
	devNull, err := os.Open("/dev/null")
	if err != nil {
		t.Fatalf("open /dev/null: %v", err)
	}
	os.Stdin = devNull

	// Save all flag vars that might be polluted by previous tests.
	saveValidate := validateFlag
	saveNoTUI := noTuiFlag
	saveProvider := providerFlag
	saveModel := modelFlag
	saveConfig := configFile
	saveAgent := agentFlag
	saveScope := scopeFile
	saveSysPrompt := systemPrompt
	saveLogLevel := logLevelFlag
	t.Cleanup(func() {
		os.Stdin = oldStdin
		devNull.Close()
		validateFlag = saveValidate
		noTuiFlag = saveNoTUI
		providerFlag = saveProvider
		modelFlag = saveModel
		configFile = saveConfig
		agentFlag = saveAgent
		scopeFile = saveScope
		systemPrompt = saveSysPrompt
		logLevelFlag = saveLogLevel
		os.RemoveAll(expectedDir)
	})

	// Reset flag vars to defaults (they may have been set by previous
	// tests and cobra does NOT reset them between runs).
	validateFlag = false
	noTuiFlag = false
	providerFlag = ""
	modelFlag = ""
	configFile = ""
	agentFlag = ""
	scopeFile = ""
	systemPrompt = ""
	logLevelFlag = "info"

	rootCmd.InitDefaultHelpFlag()
	rootCmd.Flags().Set("help", "false")
	rootCmd.SetArgs([]string{
		"--provider", "ollama", "--config", cfgPath, "--no-tui",
	})

	err = rootCmd.Execute()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The literal ~/ directory should NOT exist.
	if _, err := os.Stat(literalDir); !os.IsNotExist(err) {
		t.Errorf("literal tilde dir %s should not exist", literalDir)
	}

	// The expanded home-relative directory should exist.
	if _, err := os.Stat(expectedDir); os.IsNotExist(err) {
		t.Errorf("expanded workdir %s should exist", expectedDir)
	}
}

// TestRootCmd_ValidateFlag_InvalidConfig_ExitsOne checks that --validate with
// invalid config returns an error.
func TestRootCmd_ValidateFlag_InvalidConfig_ExitsOne(t *testing.T) {
	rootCmd.InitDefaultHelpFlag()
	rootCmd.Flags().Set("help", "false")
	rootCmd.SetArgs([]string{"--validate", "--provider", "nonexistent"})

	err := rootCmd.Execute()
	if err == nil {
		t.Fatal("expected error for invalid config, got nil")
	}
	if !strings.Contains(err.Error(), "config invalid:") {
		t.Errorf("want 'config invalid:' prefix in error, got: %v", err)
	}
}

// TestLedgerSetCLI_RedactionAndCaps verifies `shmorby ledger set`
// applies the same redaction and size caps as the ledger_set agent
// tool (review fix: CLI previously bypassed both).
func TestLedgerSetCLI_RedactionAndCaps(t *testing.T) {

	baseDir := t.TempDir()
	dataDir := filepath.Join(baseDir, "shmorby")
	t.Setenv("XDG_DATA_HOME", baseDir)
	t.Setenv("LOCALAPPDATA", baseDir)

	// JSON-keyed secrets must be redacted before storage.
	err := runLedgerSet(nil, []string{
		"creds", `{"password":"hunter2","host":"web1"}`,
	})
	if err != nil {
		t.Fatalf("runLedgerSet: %v", err)
	}

	l, err := ledger.OpenAt(dataDir)
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	data, ok := l.Get("creds")
	if err := l.Close(); err != nil {
		t.Fatalf("close ledger: %v", err)
	}
	if !ok {
		t.Fatal("creds section not found")
	}
	if strings.Contains(string(data), "hunter2") {
		t.Errorf("secret not redacted via CLI: %s", data)
	}
	if !strings.Contains(string(data), "[REDACTED]") {
		t.Errorf("expected [REDACTED] marker, got: %s", data)
	}
	if !strings.Contains(string(data), "web1") {
		t.Errorf("non-secret data lost: %s", data)
	}

	// Oversized payloads must be rejected.
	largeData := make([]byte, ledger.MaxSectionBytes+100)
	for i := range largeData {
		largeData[i] = 'x'
	}
	err = runLedgerSet(nil, []string{"big", `"` + string(largeData) + `"`})
	if err == nil {
		t.Error("want error for oversized payload, got nil")
	}
	if !strings.Contains(err.Error(), "cap") {
		t.Errorf("error should mention cap: %v", err)
	}
}

// TestReportIncompleteAudit_WarnsInFlightOnly checks the startup
// consistency check warns for in-flight executions missing a terminal
// audit record and ignores finished or historical rows.
func TestReportIncompleteAudit_WarnsInFlightOnly(t *testing.T) {
	store, err := session.NewStore(":memory:")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	auditStore, err := audit.NewAuditStore(":memory:")
	if err != nil {
		t.Fatalf("NewAuditStore: %v", err)
	}
	t.Cleanup(func() { _ = auditStore.Close() })
	logger := audit.NewLogger(auditStore, 1, time.Millisecond, 0)
	t.Cleanup(logger.Close)

	now := time.Now().UTC()
	for _, rec := range []execution.Record{
		{
			ID: "exec-missing", SessionID: "s1", Tool: "shell",
			Status: execution.StatusRunning, CreatedAt: now,
		},
		{
			ID: "exec-done", SessionID: "s1", Tool: "shell",
			Status: execution.StatusRunning, CreatedAt: now,
		},
		{
			ID: "exec-historic", SessionID: "s1", Tool: "shell",
			Status: execution.StatusSucceeded, CreatedAt: now,
		},
	} {
		if err := store.CreateExecution(rec); err != nil {
			t.Fatalf("CreateExecution %s: %v", rec.ID, err)
		}
	}
	if err := logger.LogLifecycleSync(audit.LifecycleEvent{
		Type: "execution_finished", ExecutionID: "exec-done",
		Status: "succeeded",
	}); err != nil {
		t.Fatalf("LogLifecycleSync: %v", err)
	}

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	reportIncompleteAudit(store, logger)

	log := buf.String()
	if !strings.Contains(log, "exec-missing") {
		t.Errorf("no warning for exec-missing, log: %s", log)
	}
	if strings.Contains(log, "exec-done") {
		t.Errorf("unexpected warning for exec-done, log: %s", log)
	}
	if strings.Contains(log, "exec-historic") {
		t.Errorf("unexpected warning for historical row, log: %s", log)
	}
}

func TestConfigCommands_SetGetUnsetPath(t *testing.T) {
	configHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	path := filepath.Join(t.TempDir(), "shmorby.yaml")
	if err := os.WriteFile(path,
		[]byte("provider: ollama\ncontext:\n  mode: auto # keep\n"),
		0o600); err != nil {
		t.Fatal(err)
	}
	oldConfig := configFile
	defer func() {
		configFile = oldConfig
		_ = rootCmd.PersistentFlags().Set("config", oldConfig)
	}()

	run := func(args ...string) (string, error) {
		buf := new(bytes.Buffer)
		rootCmd.SetOut(buf)
		rootCmd.SetErr(buf)
		rootCmd.SetArgs(args)
		err := rootCmd.Execute()
		return buf.String(), err
	}

	if _, err := run("--config", path, "config", "set",
		"context.mode", "conservative", "--file", path); err != nil {
		t.Fatalf("config set: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "mode: conservative # keep") {
		t.Errorf("config set lost comment or value: %q", data)
	}
	out, err := run("--config", path, "config", "get",
		"context.mode", "--origin")
	if err != nil {
		t.Fatalf("config get: %v", err)
	}
	if !strings.Contains(out, "conservative") ||
		!strings.Contains(out, "supplied by") {
		t.Errorf("config get output = %q", out)
	}
	out, err = run("--config", path, "config", "path")
	if err != nil {
		t.Fatalf("config path: %v", err)
	}
	if !strings.Contains(out, filepath.Base(path)) {
		t.Errorf("config path output = %q", out)
	}
	if _, err := run("--config", path, "config", "unset",
		"context.mode", "--file", path); err != nil {
		t.Fatalf("config unset: %v", err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "mode:") {
		t.Errorf("config unset kept mode key: %q", data)
	}
}
