package llm

import (
	"fmt"
	"strings"

	"shmorby/internal/config"
)

type openAIToolsMode int

const (
	openAIToolsDefault openAIToolsMode = iota
	openAIToolsEffortNone
	openAIToolsResponsesOnly
)

const (
	openAIAPIAuto      = "auto"
	openAIAPIChat      = "chat"
	openAIAPIResponses = "responses"
)

const (
	openAIPlatformDefault = config.OpenAIPlatformOpenAI
	openAIPlatformAzure   = config.OpenAIPlatformAzure
)

const (
	openAIAuthBearer = config.OpenAIAuthBearer
	openAIAuthAPIKey = config.OpenAIAuthAPIKey
)

var reasoningEfforts = []string{
	"none", "minimal", "low", "medium", "high", "xhigh", "max",
}

// Reports when a model cannot use tools on the selected OpenAI transport.
type OpenAIToolCapabilityError struct {
	Model     string
	Transport string
}

// Formats a capability error with the selected model and transport.
func (e *OpenAIToolCapabilityError) Error() string {

	return fmt.Sprintf(
		"openai: model %q cannot call tools on /v1/%s; "+
			"set openai.api or models.<id>.api to auto or responses",
		e.Model, e.Transport,
	)
}

var openAIToolsModes = map[string]openAIToolsMode{
	"gpt-5.4":       openAIToolsEffortNone,
	"gpt-5.5":       openAIToolsEffortNone,
	"gpt-5.6":       openAIToolsEffortNone,
	"gpt-6-sol":     openAIToolsEffortNone,
	"gpt-6-luna":    openAIToolsEffortNone,
	"gpt-6-astra":   openAIToolsResponsesOnly,
	"gpt-6-cyber":   openAIToolsResponsesOnly,
	"gpt-6.1-sol":   openAIToolsResponsesOnly,
	"gpt-6.1-terra": openAIToolsResponsesOnly,
	"gpt-6.2-astra": openAIToolsResponsesOnly,
	"gpt-6.2-sol":   openAIToolsResponsesOnly,
}

// Returns the supported tool mode for a model, including snapshot IDs.
func openAIToolsModeFor(model string) openAIToolsMode {
	model = bareOpenAIModel(model)
	best := 0
	mode := openAIToolsDefault
	for prefix, candidate := range openAIToolsModes {
		if len(prefix) <= best || !modelNameMatches(model, prefix) {
			continue
		}

		best = len(prefix)
		mode = candidate
	}

	if best > 0 {

		return mode
	}

	if modelNameMatches(model, "gpt-6") {

		return openAIToolsResponsesOnly
	}

	return openAIToolsDefault
}

// Removes a vendor prefix and normalizes the model name.
func bareOpenAIModel(model string) string {
	if i := strings.LastIndexByte(model, '/'); i >= 0 {
		model = model[i+1:]
	}

	return strings.ToLower(model)
}

// Matches a model prefix only when it ends on a model-name boundary.
func modelNameMatches(model, prefix string) bool {
	if model == prefix {

		return true
	}

	if !strings.HasPrefix(model, prefix) || len(model) == len(prefix) {

		return false
	}

	switch model[len(prefix)] {
	case '-', '.', '_':

		return true
	default:

		return false
	}
}

// Applies the transport precedence: explicit config, then the
// model capability table, then the Chat Completions default.
func resolveOpenAITransport(
	api string, responsesOnly bool,
) openAITransport {
	switch api {
	case openAIAPIResponses:

		return openAITransportResponses
	case openAIAPIChat:

		return openAITransportChat
	}

	if responsesOnly {

		return openAITransportResponses
	}

	return openAITransportChat
}

// Selects the configured or automatic API transport for a model.
func openAITransportFor(cfg config.Config, model string) string {
	api := cfg.OpenAI.API
	if override := modelAPI(cfg, model); override != "" {
		api = override
	}

	return string(resolveOpenAITransport(
		api,
		openAIToolsModeFor(model) == openAIToolsResponsesOnly,
	))
}

// Returns the configured OpenAI platform preset.
func openAIPlatformName(cfg config.Config) string {
	switch cfg.OpenAI.Platform {
	case openAIPlatformAzure:

		return openAIPlatformAzure
	default:

		return openAIPlatformDefault
	}
}

// Returns the explicitly selected auth mode, defaulting to Bearer for
// OpenAI and api-key for the Azure preset.
func openAIAuthMode(cfg config.Config) string {
	if cfg.OpenAI.Auth != "" {

		return cfg.OpenAI.Auth
	}

	if openAIPlatformName(cfg) == openAIPlatformAzure {

		return openAIAuthAPIKey
	}

	return openAIAuthBearer
}

// Builds the platform descriptor with the configured auth mode.
func openAIPlatformFor(cfg config.Config) openAIPlatform {
	platform := openAIPlatformOpenAI
	if openAIPlatformName(cfg) == openAIPlatformAzure {
		platform = azureOpenAIPlatform
	}

	if openAIAuthMode(cfg) == openAIAuthAPIKey &&
		openAIPlatformName(cfg) == openAIPlatformAzure {
		platform.authHeader = "api-key"
		platform.authScheme = ""
	} else {
		platform.authHeader = "Authorization"
		platform.authScheme = "Bearer"
	}

	return platform
}

// Resolves a per-model reasoning-effort override.
func modelReasoningEffort(cfg config.Config, model string) string {
	keys := []string{model}
	bare := bareOpenAIModel(model)

	if bare != model {
		keys = append(keys, bare)
	}

	for _, key := range keys {
		if override, ok := cfg.Models[key]; ok &&
			override.ReasoningEffort != "" {

			return override.ReasoningEffort
		}
	}

	return ""
}

// Resolves per-model and global reasoning-effort settings.
func openAIReasoningEffort(cfg config.Config, model string) string {
	if effort := modelReasoningEffort(cfg, model); effort != "" {

		return effort
	}

	return cfg.OpenAI.ReasoningEffort
}

// Returns selectable effort values for a platform/model, retaining any
// configured per-model override so it can be cleared.
func ReasoningOptions(cfg config.Config, model string) []string {
	effort := modelReasoningEffort(cfg, model)
	var options []string
	supported := false
	switch cfg.Provider {
	case "openai":
		supported = IsReasoningModel(model)
	case "openrouter":
		supported = IsReasoningModel(model) &&
			openRouterTransportFor(cfg, model) == openAITransportResponses
	case "opencode_zen":
		supported = IsReasoningModel(model) &&
			zenTransportFor(cfg, model) == openAITransportResponses
	}
	if supported {
		for _, value := range reasoningEfforts {
			if value == "none" && openAIToolsModeFor(model) !=
				openAIToolsEffortNone {
				continue
			}
			options = append(options, value)
		}
	}
	if effort != "" {
		for _, value := range options {
			if value == effort {
				return options
			}
		}
		return append(options, effort)
	}
	return options
}

// Returns the model override, provider setting, or provider default.
func EffectiveReasoningEffort(cfg config.Config, model string) string {
	if cfg.Provider == "openai" {
		return openAIReasoningEffort(cfg, model)
	}
	return modelReasoningEffort(cfg, model)
}

// Returns the per-model transport override for a model, if any.
func modelAPI(cfg config.Config, model string) string {
	if override, ok := cfg.Models[model]; ok {

		return override.API
	}

	return ""
}

// Validates per-model transport overrides.
func validateModelAPIs(cfg config.Config) error {
	for model, override := range cfg.Models {
		if err := validateAPIValue(
			fmt.Sprintf("models.%s.api", model), override.API,
		); err != nil {

			return err
		}
	}

	return nil
}

// Rejects transport values outside the supported API options.
func validateAPIValue(setting, api string) error {
	switch api {
	case "", openAIAPIAuto, openAIAPIChat, openAIAPIResponses:

		return nil
	default:

		return fmt.Errorf(
			"%s must be auto, chat, or responses; got %q",
			setting, api,
		)
	}
}

// Validates the OpenAI transport and reasoning-effort configuration.
func validateOpenAIConfig(cfg config.Config) error {
	if err := validateAPIValue("openai.api", cfg.OpenAI.API); err != nil {

		return err
	}

	if err := config.ValidateOpenAIPlatform(
		cfg.OpenAI.Platform, cfg.OpenAI.BaseURL,
	); err != nil {

		return err
	}

	if err := config.ValidateOpenAIAuth(
		cfg.OpenAI.Platform, cfg.OpenAI.Auth,
	); err != nil {

		return err
	}

	if err := validateReasoningEffort(cfg.OpenAI.ReasoningEffort); err != nil {

		return fmt.Errorf("openai.reasoning_effort: %w", err)
	}

	if err := validateModelAPIs(cfg); err != nil {

		return err
	}

	return validateModelReasoningEfforts(cfg)
}

// Validates per-model reasoning-effort overrides.
func validateModelReasoningEfforts(cfg config.Config) error {
	for model, override := range cfg.Models {
		if err := validateReasoningEffort(override.ReasoningEffort); err != nil {

			return fmt.Errorf("models.%s.reasoning_effort: %w", model, err)
		}
	}

	return nil
}

// Rejects reasoning-effort values outside the supported API options.
func validateReasoningEffort(effort string) error {
	if effort == "" {

		return nil
	}

	for _, value := range reasoningEfforts {
		if effort == value {
			return nil
		}
	}
	return fmt.Errorf("unsupported value %q", effort)
}

// Describes whether tools work on the selected transport.
func openAIToolCallingInfo(cfg config.Config, model string) (bool, string) {
	transport := openAITransportFor(cfg, model)

	if openAIToolsModeFor(model) == openAIToolsResponsesOnly &&
		transport == openAIAPIChat {

		return false, "Responses only; set openai.api or " +
			"models.<id>.api to auto or responses"
	}

	if transport == openAIAPIResponses {

		return true, "Responses API"
	}

	if openAIToolsModeFor(model) == openAIToolsEffortNone {

		return true, "Chat Completions (reasoning_effort: none)"
	}

	return true, "Chat Completions"
}
