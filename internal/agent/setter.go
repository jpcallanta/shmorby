package agent

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"shmorby/internal/config"
	ctxcomp "shmorby/internal/context"
	"shmorby/internal/llm"
	"shmorby/internal/tools"

	"gopkg.in/yaml.v3"
)

var (
	// ErrModelSelectionUnchanged reports that a selection had no changes.
	ErrModelSelectionUnchanged = errors.New("model selection unchanged")
)

// ParamInfo describes one overrideable parameter for /help output.
type ParamInfo struct {
	Key             string
	CurrentValue    string
	ValidOptions    string
	Type            string
	RequiresRestart bool
}

// ConfigOverrider applies runtime config changes and propagates them
// to the affected runtime components.
type ConfigOverrider struct {
	cfg       *config.Config
	mu        sync.RWMutex
	provider  *llm.Provider
	sessionID string

	registry   *tools.Registry
	compressor *ctxcomp.Compressor

	themeApplier   func(name string)
	logLevelSetter func(level string)
	memStore       interface{ SetAutoCapture(bool) }

	// sessionMetaUpdater is called after a successful Set so the
	// session's persisted metadata can be kept in sync with the
	// live config.
	sessionMetaUpdater func()
	configWriter       func(string, []byte, bool, string, bool) (string, error)
	configUnsetter     func(string, string, bool) (bool, string, error)
	configWriteCheck   func(string, []byte, string, bool) error
	configUnsetCheck   func(string, string, bool) error
	configPathResolver func(string) (string, error)
	configAudit        func(ConfigMutation) error
	configEvent        func(ConfigMutation) error
}

// ConfigMutation describes a redacted config update for audit and events.
type ConfigMutation struct {
	Key           string
	OldValue      string
	ValueRedacted string
	Apply         string
	Status        string
	Saved         bool
	Path          string
}

// SetOptions controls one runtime config mutation.
type SetOptions struct {
	SessionOnly bool
	SaveSecret  bool
	Force       bool
	YAML        bool
	String      bool
	File        string
}

// OverriderOption is a functional option for attaching optional references.
type OverriderOption func(*ConfigOverrider)

// Sets the log level callback.
func WithLogLevelSetter(fn func(level string)) OverriderOption {
	return func(co *ConfigOverrider) { co.logLevelSetter = fn }
}

// Sets a callback invoked after each successful config override.
// It propagates runtime changes (provider, model, agent) to the
// session's persisted metadata so they survive a restart.
func WithSessionMetaUpdater(fn func()) OverriderOption {
	return func(co *ConfigOverrider) { co.sessionMetaUpdater = fn }
}

// Sets the config writer used for persistent runtime mutations.
func WithConfigWriter(
	fn func(string, []byte, bool, string, bool) (string, error),
) OverriderOption {
	return func(co *ConfigOverrider) { co.configWriter = fn }
}

// Sets the preflight check for persistent runtime config values.
func WithConfigWriteCheck(
	fn func(string, []byte, string, bool) error,
) OverriderOption {
	return func(co *ConfigOverrider) { co.configWriteCheck = fn }
}

// Sets the config path remover used by persistent runtime unsets.
func WithConfigUnsetter(
	fn func(string, string, bool) (bool, string, error),
) OverriderOption {
	return func(co *ConfigOverrider) { co.configUnsetter = fn }
}

// Sets the preflight check for persistent runtime config removals.
func WithConfigUnsetCheck(
	fn func(string, string, bool) error,
) OverriderOption {
	return func(co *ConfigOverrider) { co.configUnsetCheck = fn }
}

// Sets the path resolver used by the interactive config path command.
func WithConfigPathResolver(fn func(string) (string, error)) OverriderOption {
	return func(co *ConfigOverrider) { co.configPathResolver = fn }
}

// Sets callbacks for config mutation audit and event publication.
func WithConfigMutationObservers(
	audit func(ConfigMutation) error,
	event func(ConfigMutation) error,
) OverriderOption {
	return func(co *ConfigOverrider) {
		co.configAudit = audit
		co.configEvent = event
	}
}

// Sets the session ID for rebuilt providers that require it.
func WithSessionID(id string) OverriderOption {
	return func(co *ConfigOverrider) { co.sessionID = id }
}

// Sets the memory store for runtime config propagation.
// Accepts any type to avoid importing memory here; the concrete
// *memory.sqliteStore implements SetAutoCapture.
func WithMemoryStore(store any) OverriderOption {
	return func(co *ConfigOverrider) {
		if s, ok := store.(interface{ SetAutoCapture(bool) }); ok {
			co.memStore = s
		}
	}
}

// Creates an overrider with live component references.
func NewConfigOverrider(
	cfg *config.Config,
	provider *llm.Provider,
	registry *tools.Registry,
	compressor *ctxcomp.Compressor,
	opts ...OverriderOption,
) *ConfigOverrider {
	co := &ConfigOverrider{
		cfg:        cfg,
		provider:   provider,
		registry:   registry,
		compressor: compressor,
	}
	for _, opt := range opts {
		opt(co)
	}
	return co
}

// ConfigPath returns the selected YAML write target.
func (co *ConfigOverrider) ConfigPath(file string) (string, error) {
	co.mu.RLock()
	defer co.mu.RUnlock()
	if co.configPathResolver == nil {
		return "", fmt.Errorf("config path is unavailable")
	}
	return co.configPathResolver(file)
}

// Set applies a config override using the default persistence policy.
func (co *ConfigOverrider) Set(param, value string) (string, error) {
	return co.SetWithOptions(param, value, SetOptions{})
}

// Applies a provider, model, and optional per-model reasoning selection
// as one live config mutation. File writes use the existing single-key
// writer and can therefore partially succeed. An unchanged selection
// returns ErrModelSelectionUnchanged.
func (co *ConfigOverrider) SetMany(
	paths, values []string, opts SetOptions,
) (string, error) {
	co.mu.Lock()
	defer co.mu.Unlock()

	if co.provider == nil || *co.provider == nil {
		return "", fmt.Errorf("live provider unavailable")
	}
	if len(paths) == 0 || len(paths) != len(values) {
		return "", fmt.Errorf(
			"paths and values must have the same non-zero length",
		)
	}

	candidate := *co.cfg
	var err error
	keys := make([]config.Key, len(paths))
	encoded := make([][]byte, len(paths))
	oldValues := make([]any, len(paths))
	oldFound := make([]bool, len(paths))
	unset := make([]bool, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for i, path := range paths {
		if _, ok := seen[path]; ok {
			return "", fmt.Errorf("duplicate config path %q", path)
		}
		seen[path] = struct{}{}
		key, ok := config.LookupKey(path)
		if !ok || (path != "provider" && path != "model" &&
			!isModelReasoningEffortPath(path)) {
			return "", fmt.Errorf("unsupported config path %q", path)
		}
		keys[i] = key
		oldValues[i], err = config.ConfigValue(*co.cfg, path)
		oldFound[i] = err == nil
		if isModelReasoningEffortPath(path) && values[i] == "" {
			encoded[i], _, err = normalizeSetValue(key, "", opts)
			if err != nil {
				return "", err
			}
			writerOnly := !opts.SessionOnly && co.configWriter != nil &&
				co.configUnsetter == nil
			if writerOnly {
				candidate, err = config.SetConfigValue(
					candidate, path, encoded[i],
				)
			} else {
				candidate, err = config.UnsetConfigValue(candidate, path)
				unset[i] = true
			}
			if err != nil {
				return "", fmt.Errorf("unset %s: %w", path, err)
			}
			continue
		}
		encoded[i], _, err = normalizeSetValue(key, values[i], opts)
		if err != nil {
			return "", err
		}
		candidate, err = config.SetConfigValue(candidate, path, encoded[i])
		if err != nil {
			return "", fmt.Errorf("set %s: %w", path, err)
		}
	}
	if candidate.Model == "" {
		return "", fmt.Errorf("model is required")
	}
	changedPaths := make([]string, 0, len(paths))
	changedKeys := make([]config.Key, 0, len(keys))
	changedEncoded := make([][]byte, 0, len(encoded))
	changedOldValues := make([]any, 0, len(oldValues))
	changedUnset := make([]bool, 0, len(unset))
	for i, path := range paths {
		changed := oldFound[i] && oldValues[i] != ""
		if !unset[i] {
			newValue, newErr := config.ConfigValue(candidate, path)
			if newErr != nil {
				return "", newErr
			}
			changed = !oldFound[i] ||
				!reflect.DeepEqual(oldValues[i], newValue)
		}
		if changed {
			changedPaths = append(changedPaths, path)
			changedKeys = append(changedKeys, keys[i])
			changedEncoded = append(changedEncoded, encoded[i])
			changedOldValues = append(changedOldValues, oldValues[i])
			changedUnset = append(changedUnset, unset[i])
		}
	}
	if len(changedPaths) == 0 {
		return "", ErrModelSelectionUnchanged
	}
	paths, keys, encoded = changedPaths, changedKeys, changedEncoded
	oldValues, unset = changedOldValues, changedUnset
	if err := config.ValidateConfigMutation(candidate, "provider"); err != nil {
		return "", fmt.Errorf("invalid model selection: %w", err)
	}
	newProv, err := llm.NewProvider(candidate)
	if err != nil {
		return "", fmt.Errorf("cannot apply model selection: %w", err)
	}
	if !opts.SessionOnly && co.configWriter != nil {
		for i, path := range paths {
			if unset[i] {
				if co.configUnsetCheck != nil {
					if err := co.configUnsetCheck(
						path, opts.File, opts.Force,
					); err != nil && !errors.Is(
						err, config.ErrConfigWriteUnavailable,
					) {
						return "", err
					}
				}
				continue
			}
			if co.configWriteCheck != nil {
				if err := co.configWriteCheck(
					path, encoded[i], opts.File, opts.Force,
				); err != nil && !errors.Is(
					err, config.ErrConfigWriteUnavailable,
				) {
					return "", err
				}
			}
		}
	}

	*co.cfg = candidate
	co.swapProvider(newProv)
	for _, path := range paths {
		if path == "provider" || path == "model" {
			llm.InvalidateModelInfo(candidate.Model)
			break
		}
	}

	var writeErrs []error
	savedPath := ""
	saved := false
	// An unset path reaches this loop only when an unsetter is available.
	if !opts.SessionOnly && co.configWriter != nil {
		for i, path := range paths {
			if unset[i] {
				changed, target, writeErr := co.configUnsetter(
					path, opts.File, opts.Force,
				)
				if writeErr != nil {
					writeErrs = append(writeErrs, writeErr)
				} else if changed {
					saved, savedPath = true, target
				}
				continue
			}
			target, writeErr := co.configWriter(
				path, encoded[i], keys[i].Secret, opts.File, opts.Force,
			)
			if writeErr != nil {
				writeErrs = append(writeErrs, writeErr)
			} else {
				saved, savedPath = true, target
			}
		}
	}
	if co.sessionMetaUpdater != nil {
		co.sessionMetaUpdater()
	}

	status := "applied"
	if len(writeErrs) > 0 {
		status = "unsaved"
	} else if saved {
		status = "saved"
	}
	for i, path := range paths {
		newValue, _ := config.ConfigValue(candidate, path)
		value := ConfigAuditValue(keys[i], newValue)
		if unset[i] {
			value = "<unset>"
		}
		if err := co.emitConfigMutation(ConfigMutation{
			Key: path, OldValue: ConfigAuditValue(keys[i], oldValues[i]),
			ValueRedacted: value, Apply: "live", Status: status,
			Saved: saved && len(writeErrs) == 0, Path: savedPath,
		}); err != nil {
			return "", fmt.Errorf("config changed but notification failed: %w", err)
		}
	}

	msg := "model selection applied"
	switch {
	case len(writeErrs) > 0:
		msg += fmt.Sprintf(
			" (applied; NOT saved: %v)", errors.Join(writeErrs...),
		)
	case saved:
		msg += fmt.Sprintf(" (saved to %s)", savedPath)
	case opts.SessionOnly:
		msg += " (not saved; session only)"
	}
	return msg, nil
}

// Unset removes a config value using the default persistence policy.
func (co *ConfigOverrider) Unset(path string) (string, error) {
	return co.UnsetWithOptions(path, SetOptions{})
}

// UnsetWithOptions removes a registered config value and applies its default.
func (co *ConfigOverrider) UnsetWithOptions(
	path string, opts SetOptions,
) (msg string, err error) {
	co.mu.Lock()
	defer co.mu.Unlock()
	key, ok := config.LookupKey(path)
	if !ok {
		return "", fmt.Errorf("unknown config parameter %q - try /help", path)
	}
	defaultValue, found, err := config.DefaultValue(path)
	if err != nil {
		return "", err
	}
	var candidate config.Config
	if found {
		candidate, err = config.SetConfigValue(*co.cfg, path, defaultValue)
	} else {
		candidate, err = config.UnsetConfigValue(*co.cfg, path)
	}
	if err != nil {
		return "", fmt.Errorf("unset %s: %w", path, err)
	}
	oldValue, _ := config.ConfigValue(*co.cfg, path)
	if err := config.ValidateConfigMutation(candidate, path); err != nil {
		return "", fmt.Errorf("invalid config after unset: %w", err)
	}
	liveModelReasoning := isModelReasoningEffortPath(path)
	var replacement llm.Provider
	if liveModelReasoning {
		if co.provider == nil || *co.provider == nil {
			return "", fmt.Errorf("live provider unavailable")
		}
		replacement, err = llm.NewProvider(candidate)
		if err != nil {
			return "", fmt.Errorf("cannot apply reasoning effort: %w", err)
		}
	}
	if !opts.SessionOnly && co.configUnsetter != nil &&
		co.configUnsetCheck != nil {
		if err := co.configUnsetCheck(path, opts.File, opts.Force); err != nil &&
			!errors.Is(err, config.ErrConfigWriteUnavailable) {
			return "", err
		}
	}
	if liveModelReasoning {
		*co.cfg = candidate
		co.swapProvider(replacement)
		llm.InvalidateModelInfo(candidate.Model)
		msg = path + " removed (default applied)"
	} else if !key.Restart {
		if found {
			_, normalized, encodeErr := config.EncodeValue(
				key, string(defaultValue), false,
			)
			if encodeErr == nil {
				msg, err = co.setLegacy(path, normalized)
			} else {
				msg, err = "", encodeErr
			}
		} else {
			*co.cfg = candidate
			msg = path + " removed (default applied)"
		}
		if err != nil {
			return "", err
		}
	} else {
		*co.cfg = candidate
		msg = path + " removed (restart to apply)"
	}
	saved := false
	savedPath := ""
	status := "applied"
	if key.Restart && !liveModelReasoning {
		status = "deferred"
	}
	if !opts.SessionOnly && co.configUnsetter != nil {
		changed, target, writeErr := co.configUnsetter(
			path, opts.File, opts.Force,
		)
		if writeErr != nil {
			status = "unsaved"
			msg += fmt.Sprintf(" (applied; NOT saved: %v)", writeErr)
		} else if changed {
			saved, savedPath = true, target
			msg += fmt.Sprintf(" (saved to %s)", target)
		} else {
			msg += " (no file change)"
		}
	} else if opts.SessionOnly {
		msg += " (not saved; session only)"
	}
	if co.sessionMetaUpdater != nil {
		co.sessionMetaUpdater()
	}
	apply := "restart"
	if !key.Restart || liveModelReasoning {
		apply = "live"
	}
	mutation := ConfigMutation{
		Key: path, OldValue: ConfigAuditValue(key, oldValue),
		ValueRedacted: "<unset>", Apply: apply, Status: status,
		Saved: saved, Path: savedPath,
	}
	if err := co.emitConfigMutation(mutation); err != nil {
		return msg, fmt.Errorf("config removed but notification failed: %w", err)
	}
	return msg, nil
}

// SetWithOptions validates, applies, and optionally persists a config value.
func (co *ConfigOverrider) SetWithOptions(
	param, value string, opts SetOptions,
) (msg string, err error) {
	co.mu.Lock()
	defer co.mu.Unlock()

	path := param
	if param == "apikey" {
		switch co.cfg.Provider {
		case "openai":
			path = "openai.api_key"
		case "openrouter":
			path = "openrouter.api_key"
		case "opencode_zen":
			path = "opencode_zen.api_key"
		case "ollama":
			return "", fmt.Errorf(
				"ollama has no API key; set base URL via config",
			)
		default:
			return "", fmt.Errorf("unknown provider %q", co.cfg.Provider)
		}
	}
	key, ok := config.LookupKey(path)
	if !ok {
		return "", fmt.Errorf("unknown config parameter %q - try /help", param)
	}
	if opts.YAML && key.Kind != config.KindYAML &&
		key.Kind != config.KindStringList {
		return "", fmt.Errorf("--yaml requires a map, object, or list path")
	}
	valueBytes, normalized, err := normalizeSetValue(key, value, opts)
	if err != nil {
		return "", err
	}
	candidate, err := config.SetConfigValue(*co.cfg, path, valueBytes)
	if err != nil {
		return "", fmt.Errorf("set %s: %w", path, err)
	}
	if err := config.ValidateConfigMutation(candidate, path); err != nil {
		return "", fmt.Errorf("invalid %s: %w", path, err)
	}
	oldValue, _ := config.ConfigValue(*co.cfg, path)
	liveModelReasoning := isModelReasoningEffortPath(path)
	var replacement llm.Provider
	if liveModelReasoning {
		if co.provider == nil || *co.provider == nil {
			return "", fmt.Errorf("live provider unavailable")
		}
		replacement, err = llm.NewProvider(candidate)
		if err != nil {
			return "", fmt.Errorf("cannot apply reasoning effort: %w", err)
		}
	}
	if !opts.SessionOnly && (!key.Secret || opts.SaveSecret) &&
		co.configWriter != nil && co.configWriteCheck != nil {
		if err := co.configWriteCheck(
			path, valueBytes, opts.File, opts.Force,
		); err != nil && !errors.Is(err, config.ErrConfigWriteUnavailable) {
			return "", err
		}
	}

	if liveModelReasoning {
		*co.cfg = candidate
		co.swapProvider(replacement)
		llm.InvalidateModelInfo(candidate.Model)
		msg = fmt.Sprintf("%s set (provider reconnecting...)", path)
	} else if param == "apikey" || !key.Restart {
		msg, err = co.setLegacy(param, normalized)
		if err != nil {
			return "", err
		}
	} else {
		*co.cfg = candidate
		msg = fmt.Sprintf("%s set (restart to apply)", path)
	}
	saved := false
	savedPath := ""
	status := "applied"
	if key.Restart && param != "apikey" && !liveModelReasoning {
		status = "deferred"
	}
	if key.Secret && !opts.SaveSecret {
		msg += " (not saved; use --save to persist a literal secret)"
	} else if !opts.SessionOnly && co.configWriter != nil {
		target, writeErr := co.configWriter(
			path, valueBytes, key.Secret, opts.File, opts.Force,
		)
		if writeErr != nil {
			status = "unsaved"
			msg += fmt.Sprintf(" (applied; NOT saved: %v)", writeErr)
		} else {
			saved, savedPath = true, target
			msg += fmt.Sprintf(" (saved to %s)", target)
		}
	} else if opts.SessionOnly {
		msg += " (not saved; session only)"
	}
	if co.sessionMetaUpdater != nil {
		co.sessionMetaUpdater()
	}
	newValue, _ := config.ConfigValue(*co.cfg, path)
	apply := "live"
	if key.Restart && param != "apikey" && !liveModelReasoning {
		apply = "restart"
	}
	mutation := ConfigMutation{
		Key: path, OldValue: ConfigAuditValue(key, oldValue),
		ValueRedacted: ConfigAuditValue(key, newValue), Apply: apply,
		Status: status, Saved: saved, Path: savedPath,
	}
	if err := co.emitConfigMutation(mutation); err != nil {
		return msg, fmt.Errorf("config changed but notification failed: %w", err)
	}
	return msg, nil
}

// Reports whether path names the picker-supported per-model effort key.
func isModelReasoningEffortPath(path string) bool {
	return strings.HasPrefix(path, "models[") &&
		strings.HasSuffix(path, "].reasoning_effort")
}

func normalizeSetValue(
	key config.Key, value string, opts SetOptions,
) ([]byte, string, error) {
	return config.EncodeValue(key, value, opts.String)
}

// ConfigAuditValue returns a bounded, redacted config value for audit.
func ConfigAuditValue(key config.Key, value any) string {
	if key.Secret {
		return "<redacted>"
	}
	if value == nil {
		return "<unset>"
	}
	text := fmt.Sprint(value)
	if key.Kind == config.KindYAML || key.Kind == config.KindStringList ||
		len(text) > 1024 {
		data, err := yaml.Marshal(value)
		if err != nil {
			data = []byte(text)
		}
		digest := sha256.Sum256(data)
		return fmt.Sprintf("<sha256:%x>", digest)
	}
	return text
}

func (co *ConfigOverrider) emitConfigMutation(
	mutation ConfigMutation,
) error {
	var errs []error
	if co.configAudit != nil {
		if err := co.configAudit(mutation); err != nil {
			errs = append(errs, fmt.Errorf("audit config change: %w", err))
		}
	}
	if co.configEvent != nil {
		if err := co.configEvent(mutation); err != nil {
			errs = append(errs, fmt.Errorf("publish config change: %w", err))
		}
	}
	return errors.Join(errs...)
}

// setLegacy applies the live function registered for a configuration key.
func (co *ConfigOverrider) setLegacy(param, value string) (string, error) {
	applier, ok := liveAppliers[param]
	if !ok {
		return "", fmt.Errorf("no live applier registered for %q", param)
	}
	return applier(co, value)
}

// --- Provider & Model setters ---

// Handles provider changes. Creates a new provider instance
// and updates the shared provider pointer if non-nil.
func (co *ConfigOverrider) setProvider(value string) (string, error) {
	if err := config.ValidateProvider(value); err != nil {
		return "", err
	}

	// Build before committing so a failed switch leaves cfg intact.
	cfg := *co.cfg
	cfg.Provider = value
	newProv, err := llm.NewProvider(cfg)
	if err != nil {
		return "", fmt.Errorf("cannot switch provider: %w", err)
	}
	co.cfg.Provider = value
	co.swapProvider(newProv)

	return fmt.Sprintf(
		"provider set to %q (provider reconnecting...)", value,
	), nil
}

// Updates the model and invalidates cached model info.
func (co *ConfigOverrider) setModel(value string) (string, error) {
	co.cfg.Model = value
	llm.InvalidateModelInfo(value)

	return fmt.Sprintf("model set to %q", value), nil
}

// Sets the API key for the current provider and reconnects.
func (co *ConfigOverrider) setAPIKey(value string) (string, error) {
	switch co.cfg.Provider {
	case "openai":
		co.cfg.OpenAI.APIKey = value
	case "openrouter":
		co.cfg.OpenRouter.APIKey = value
	case "opencode_zen":
		co.cfg.OpencodeZen.APIKey = value
	case "ollama":
		return "", fmt.Errorf(
			"ollama has no API key; set base URL via config",
		)
	default:
		return "", fmt.Errorf("unknown provider %q",
			co.cfg.Provider)
	}
	newProv, err := llm.NewProvider(*co.cfg)
	if err != nil {
		return "", fmt.Errorf(
			"cannot reconnect with new key: %w", err,
		)
	}
	co.swapProvider(newProv)
	llm.InvalidateModelInfo(co.cfg.Model)

	return "apikey set (provider reconnecting...)", nil
}

// Applies the stored session ID to rebuilt providers that need it,
// then publishes the new provider. Caller must hold co.mu.
func (co *ConfigOverrider) swapProvider(newProv llm.Provider) {
	if sp, ok := newProv.(llm.SessionProvider); ok &&
		co.sessionID != "" {
		sp.SetSessionID(co.sessionID)
	}
	if co.provider != nil {
		*co.provider = newProv
	}
}

// --- Agent setters ---

// Validates and sets the default agent mode.
func (co *ConfigOverrider) setAgentDefault(value string) (string, error) {
	if err := config.ValidateAgent(value); err != nil {
		return "", err
	}
	co.cfg.Agent.Default = value
	return fmt.Sprintf("agent.default set to %q", value), nil
}

// Parses and validates the max tool
// iterations value, rejecting out-of-range inputs.
func (co *ConfigOverrider) setAgentMaxToolIterations(
	value string,
) (string, error) {
	n, err := strconv.Atoi(value)
	if err != nil {
		return "", fmt.Errorf(
			"agent.max_tool_iterations must be an integer",
		)
	}
	if n < 1 || n > 100 {
		return "", fmt.Errorf(
			"agent.max_tool_iterations must be between 1 and 100",
		)
	}
	co.cfg.Agent.MaxToolIterations = n
	return fmt.Sprintf(
		"agent.max_tool_iterations set to %d", n,
	), nil
}

// Sets the agent shell path and propagates to the
// shell tool if present in the registry.
func (co *ConfigOverrider) setAgentShell(value string) (string, error) {
	co.cfg.Agent.Shell = value
	if co.registry != nil {
		if t, ok := co.registry.Lookup(tools.ToolShell); ok {
			if s, ok := t.(interface{ SetShell(string) }); ok {
				s.SetShell(value)
			}
		}
	}

	return fmt.Sprintf("agent.shell set to %q", value), nil
}

// --- Tool setters ---

// Parses and validates the timeout value, then
// propagates it to all tools that support SetDefaultTimeout.
func (co *ConfigOverrider) setToolsTimeout(value string) (string, error) {
	n, err := strconv.Atoi(value)
	if err != nil {
		return "", fmt.Errorf(
			"tools.timeout must be an integer",
		)
	}
	if n < 1 || n > 3600 {
		return "", fmt.Errorf(
			"tools.timeout must be between 1 and 3600",
		)
	}
	co.cfg.Tools.Timeout = n
	if co.registry != nil {
		for _, name := range []string{
			tools.ToolShell, tools.ToolSSH, tools.ToolSudo, tools.ToolAWS,
		} {
			if t, ok := co.registry.Lookup(name); ok {
				if s, ok := t.(interface{ SetDefaultTimeout(int) }); ok {
					s.SetDefaultTimeout(n)
				}
			}
		}
	}

	return fmt.Sprintf("tools.timeout set to %d", n), nil
}

// Parses a boolean value and registers/unregisters
// the specified tool. setter updates the config field; factory
// creates the tool if needed.
func (co *ConfigOverrider) setToolEnabled(
	name, value string,
	setter func(bool),
	factory func() tools.Tool,
) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"tools.%s.enabled: %w", name, err,
		)
	}
	setter(b)
	co.syncTool(name, b, factory)
	return fmt.Sprintf(
		"tools.%s.enabled set to %v", name, b,
	), nil
}

// --- Permission setters ---

// Validates and sets a permission level for the
// specified tool, then propagates it to the tool via the registry.
func (co *ConfigOverrider) setPermission(param, value string) (string, error) {
	if err := config.ValidatePermissionLevel(param, value); err != nil {
		return "", err
	}
	// Extract tool name from param (e.g., "permission.shell" -> "shell").
	toolName := strings.TrimPrefix(param, "permission.")
	switch toolName {
	case tools.ToolShell:
		co.cfg.Permission.Shell = value
	case tools.ToolSSH:
		co.cfg.Permission.SSH = value
	case tools.ToolSudo:
		co.cfg.Permission.Sudo = value
	case tools.ToolAWS:
		co.cfg.Permission.AWS = value
	case tools.ToolFind:
		co.cfg.Permission.Find = value
	case tools.ToolFileRead:
		co.cfg.Permission.FileRead = value
	case tools.ToolFileEdit:
		co.cfg.Permission.FileEdit = value
	case tools.ToolFileWrite:
		co.cfg.Permission.FileWrite = value
	case tools.ToolGrep:
		co.cfg.Permission.Grep = value
	default:
		return "", fmt.Errorf(
			"unknown permission field %q", toolName,
		)
	}
	co.updateToolPerm(toolName, value)

	return fmt.Sprintf("%s set to %q", param, value), nil
}

// Parses and sets the interactive permission.
func (co *ConfigOverrider) setPermissionInteractive(
	value string,
) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"permission.interactive: %w", err,
		)
	}
	co.cfg.Permission.Interactive = b
	return fmt.Sprintf(
		"permission.interactive set to %v", b,
	), nil
}

// --- TUI setters ---

// Sets the fullscreen mode. The TUI applies the switch immediately via
// tea.EnterAltScreen/tea.ExitAltScreen.
func (co *ConfigOverrider) setTUIFullscreen(value string) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf("tui.fullscreen: %w", err)
	}
	co.cfg.TUI.Fullscreen = b
	return fmt.Sprintf("tui.fullscreen set to %v", b), nil
}

// Sets the theme and triggers the theme applier callback.
func (co *ConfigOverrider) setTUITheme(value string) (string, error) {
	co.cfg.TUI.Theme = value
	if co.themeApplier != nil {
		co.themeApplier(value)
	}

	return fmt.Sprintf("tui.theme set to %q", value), nil
}

// Parses and sets the glamour rendering mode.
func (co *ConfigOverrider) setTUIGlamour(value string) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"tui.glamour.enabled: %w", err,
		)
	}
	co.cfg.TUI.Glamour.Enabled = b
	return fmt.Sprintf(
		"tui.glamour.enabled set to %v", b,
	), nil
}

// Validates and sets the log level, propagating it
// to the log level setter callback if set.
func (co *ConfigOverrider) setTUILogLevel(value string) (string, error) {
	switch value {
	case "debug", "info", "warn", "error":
		co.cfg.TUI.Logging.DefaultLevel = value
		if co.logLevelSetter != nil {
			co.logLevelSetter(value)
		}
		return fmt.Sprintf(
			"tui.logging.default_level set to %q", value,
		), nil
	default:
		return "", fmt.Errorf(
			"tui.logging.default_level: invalid level %q "+
				"(want debug|info|warn|error)",
			value,
		)
	}
}

// Parses and sets the logging enabled flag.
func (co *ConfigOverrider) setTUILogEnabled(value string) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"tui.logging.enabled: %w", err,
		)
	}
	co.cfg.TUI.Logging.Enabled = b
	return fmt.Sprintf(
		"tui.logging.enabled set to %v", b,
	), nil
}

// --- Memory setter ---

// Parses and sets the auto capture flag,
// propagating it to the memory store if set.
func (co *ConfigOverrider) setMemoryAutoCapture(value string) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"memory.auto_capture: %w", err,
		)
	}
	co.cfg.Memory.AutoCapture = b
	if co.memStore != nil {
		co.memStore.SetAutoCapture(b)
	}
	return fmt.Sprintf(
		"memory.auto_capture set to %v", b,
	), nil
}

// --- Context setters ---

// Validates and sets the context mode, propagating
// it to the compressor if set.
func (co *ConfigOverrider) setContextMode(value string) (string, error) {
	if err := config.ValidateContextMode(value); err != nil {
		return "", err
	}
	co.cfg.Context.Mode = value
	if co.compressor != nil {
		co.compressor.SetMode(value)
	}
	return fmt.Sprintf("context.mode set to %q", value), nil
}

// Parses and sets the context enabled flag.
func (co *ConfigOverrider) setContextEnabled(value string) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"context.enabled: %w", err,
		)
	}
	co.cfg.Context.Enabled = b
	return fmt.Sprintf("context.enabled set to %v", b), nil
}

// Parses and validates the threshold value,
// then propagates it to the compressor if set.
func (co *ConfigOverrider) setContextThreshold(value string) (string, error) {
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return "", fmt.Errorf(
			"context.threshold must be a float",
		)
	}
	if f < 0.0 || f > 1.0 {
		return "", fmt.Errorf(
			"context.threshold must be between 0.0 and 1.0",
		)
	}
	co.cfg.Context.Threshold = f
	if co.compressor != nil {
		co.compressor.SetThreshold(f)
	}

	return fmt.Sprintf("context.threshold set to %.1f", f), nil
}

// Parses and sets the offload to memory flag.
func (co *ConfigOverrider) setContextOffload(value string) (string, error) {
	b, err := parseBool(value)
	if err != nil {
		return "", fmt.Errorf(
			"context.offload_to_memory: %w", err,
		)
	}
	co.cfg.Context.OffloadToMemory = b
	return fmt.Sprintf(
		"context.offload_to_memory set to %v", b,
	), nil
}

// --- Helper methods ---

// Propagates a permission level change to a tool.
func (co *ConfigOverrider) updateToolPerm(name, level string) {
	if co.registry != nil {
		if t, ok := co.registry.Lookup(name); ok {
			if s, ok := t.(interface{ SetPerm(string) }); ok {
				s.SetPerm(level)
			}
		}
	}
}

// Registers or unregisters a tool by name.
func (co *ConfigOverrider) syncTool(
	name string, enabled bool, factory func() tools.Tool,
) {
	if co.registry == nil {
		return
	}
	if enabled {
		if _, ok := co.registry.Lookup(name); !ok {
			t := factory()
			if s, ok := t.(interface{ SetDefaultTimeout(int) }); ok {
				s.SetDefaultTimeout(co.cfg.Tools.Timeout)
			}
			// Non-fatal: duplicate names are logged by the
			// registry and the existing tool is kept.
			if err := co.registry.Register(t); err != nil {
				slog.Warn("tool registration skipped",
					"name", name, "err", err)
			}
		}
	} else {
		co.registry.Unregister(name)
	}
}

// Parses common boolean string representations.
func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "true", "yes", "1":
		return true, nil
	case "false", "no", "0":
		return false, nil
	default:
		return false, fmt.Errorf(
			"cannot parse %q as bool (want true|false|yes|no|1|0)", s,
		)
	}
}

// Returns every registered non-secret config path for /help output.
func (co *ConfigOverrider) OverrideableParams() []ParamInfo {
	co.mu.RLock()
	defer co.mu.RUnlock()
	params := make([]ParamInfo, 0, len(config.Registry()))
	for _, key := range config.Registry() {
		if key.Secret {
			continue
		}
		value := "<complex>"
		if key.Kind != config.KindYAML && key.Kind != config.KindStringList {
			if current, err := config.ConfigValue(*co.cfg, key.Path); err == nil {
				value = fmt.Sprint(current)
			}
		}
		typeName := "string"
		switch key.Kind {
		case config.KindBool:
			typeName = "bool"
		case config.KindInt:
			typeName = "int"
		case config.KindFloat:
			typeName = "float"
		case config.KindStringList:
			typeName = "string list"
		case config.KindYAML:
			typeName = "YAML"
		case config.KindEnum:
			typeName = "enum"
		}
		options := "any " + typeName
		if len(key.Enum) > 0 {
			options = strings.Join(key.Enum, "|")
		}
		params = append(params, ParamInfo{
			Key: key.Path, CurrentValue: value, ValidOptions: options,
			Type: typeName, RequiresRestart: key.Restart,
		})
	}
	return params
}

// Returns the current live provider.
func (co *ConfigOverrider) Provider() llm.Provider {
	co.mu.RLock()
	defer co.mu.RUnlock()

	if co.provider != nil {
		return *co.provider
	}
	return nil
}

// Returns a copy of the current config.
func (co *ConfigOverrider) Config() config.Config {
	co.mu.RLock()
	defer co.mu.RUnlock()
	return *co.cfg
}
