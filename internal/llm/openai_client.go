package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"shmorby/internal/redact"
)

type openAITransport string

const (
	openAITransportChat      openAITransport = openAIAPIChat
	openAITransportResponses openAITransport = openAIAPIResponses
	maxOpenAITools                           = 128
)

type openAIRetryPolicy struct {
	attempts     int
	initialDelay time.Duration
	statusCodes  map[int]bool
	retryAll5xx  bool
}

type openAIPlatform struct {
	name               string
	paths              map[openAITransport]string
	modelsPath         string
	authHeader         string
	authScheme         string
	organizationHeader string
	maxTools           int
	normalizeModel     func(string) string
	normalizeBase      func(string) string
	contentTypeOnGet   bool
	retry              openAIRetryPolicy
	invalidKeyMessage  string
	mapHTTPError       func(int, openAITransport, string, []byte) error
}

type openAIClient struct {
	platform     openAIPlatform
	baseURL      string
	apiKey       string
	client       *http.Client
	extraHeaders func() http.Header
}

var openAIPlatformOpenAI = openAIPlatform{
	name: "openai",
	paths: map[openAITransport]string{
		openAITransportChat:      "/v1/chat/completions",
		openAITransportResponses: "/v1/responses",
	},
	modelsPath:         "/v1/models",
	authHeader:         "Authorization",
	authScheme:         "Bearer",
	organizationHeader: "OpenAI-Organization",
	maxTools:           maxOpenAITools,
	normalizeModel:     identityOpenAIModel,
	contentTypeOnGet:   true,
	retry: openAIRetryPolicy{
		attempts:     3,
		initialDelay: time.Second,
		statusCodes: map[int]bool{
			http.StatusTooManyRequests:     true,
			http.StatusInternalServerError: true,
			http.StatusBadGateway:          true,
			http.StatusServiceUnavailable:  true,
		},
	},
	invalidKeyMessage: "invalid API key",
	mapHTTPError:      newOpenAIPlatformHTTPError("openai"),
}

var openRouterPlatform = openAIPlatform{
	name: "openrouter",
	paths: map[openAITransport]string{
		openAITransportChat:      "/v1/chat/completions",
		openAITransportResponses: "/v1/responses",
	},
	modelsPath:     "/v1/models",
	authHeader:     "Authorization",
	authScheme:     "Bearer",
	normalizeModel: identityOpenAIModel,
	retry: openAIRetryPolicy{
		attempts:     2,
		initialDelay: 500 * time.Millisecond,
		retryAll5xx:  true,
	},
}

var opencodeZenPlatform = openAIPlatform{
	name: "opencode_zen",
	paths: map[openAITransport]string{
		openAITransportChat:      "/v1/chat/completions",
		openAITransportResponses: "/v1/responses",
	},
	modelsPath:     "/v1/models",
	authHeader:     "Authorization",
	authScheme:     "Bearer",
	normalizeModel: normalizeZenModelID,
	retry: openAIRetryPolicy{
		attempts:     2,
		initialDelay: 500 * time.Millisecond,
		retryAll5xx:  true,
	},
}

// Azure OpenAI v1 keeps deployment names as model IDs and drops the
// dated api-version query parameter used by older endpoints.
var azureOpenAIPlatform = openAIPlatform{
	name: "azure",
	paths: map[openAITransport]string{
		openAITransportChat:      "/openai/v1/chat/completions",
		openAITransportResponses: "/openai/v1/responses",
	},
	modelsPath:        "/openai/v1/models",
	normalizeModel:    identityOpenAIModel,
	normalizeBase:     normalizeAzureBaseURL,
	maxTools:          maxOpenAITools,
	contentTypeOnGet:  true,
	retry:             openAIPlatformOpenAI.retry,
	invalidKeyMessage: "invalid API key",
	mapHTTPError:      newOpenAIPlatformHTTPError("azure"),
}

// Returns a model ID unchanged.
func identityOpenAIModel(model string) string {

	return model
}

// Reports whether the platform supports a transport.
func (p openAIPlatform) supports(transport openAITransport) bool {
	_, ok := p.paths[transport]

	return ok
}

// Returns the endpoint path for a supported transport.
func (p openAIPlatform) pathFor(transport openAITransport) (string, error) {
	path, ok := p.paths[transport]

	if !ok {

		return "", fmt.Errorf(
			"%s: unsupported transport %q", p.name, transport,
		)
	}

	return path, nil
}

// Builds a client with platform auth, timeout, and optional headers.
func newOpenAIClient(
	platform openAIPlatform,
	baseURL, apiKey string,
	timeout time.Duration,
	extraHeaders func() http.Header,
) *openAIClient {

	if timeout <= 0 {

		timeout = 120 * time.Second
	}

	return &openAIClient{
		platform:     platform,
		baseURL:      platform.normalizeBaseURL(baseURL),
		apiKey:       apiKey,
		client:       &http.Client{Timeout: timeout},
		extraHeaders: extraHeaders,
	}
}

// Returns a client copy that uses the supplied base URL.
func (c *openAIClient) withBaseURL(baseURL string) *openAIClient {
	copy := *c
	copy.baseURL = c.platform.normalizeBaseURL(baseURL)

	return &copy
}

// Returns the platform's base-URL normalizer, defaulting to the
// OpenAI-compatible /v1 stripper.
func (p openAIPlatform) normalizeBaseURL(baseURL string) string {
	if p.normalizeBase != nil {

		return p.normalizeBase(baseURL)
	}

	return normalizeBaseURL(baseURL)
}

// Builds platform authentication and extra request headers.
func (c *openAIClient) requestHeaders() http.Header {
	headers := make(http.Header)

	if c.platform.authHeader != "" {

		value := c.apiKey
		if c.platform.authScheme != "" {
			value = c.platform.authScheme + " " + value
		}
		headers.Set(c.platform.authHeader, value)
	}

	if c.extraHeaders != nil {

		for key, values := range c.extraHeaders() {
			for _, value := range values {
				headers.Set(key, value)
			}
		}
	}

	return headers
}

// Sends a JSON POST request to a platform-relative path.
func (c *openAIClient) postJSONPath(
	ctx context.Context, path string, body any,
) (*http.Response, error) {
	var encoded bytes.Buffer

	if err := json.NewEncoder(&encoded).Encode(body); err != nil {

		return nil, fmt.Errorf("encode request: %w", err)
	}

	url := strings.TrimRight(c.baseURL, "/") + path

	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, url, &encoded,
	)

	if err != nil {

		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	for key, values := range c.requestHeaders() {
		for _, value := range values {
			req.Header.Set(key, value)
		}
	}

	resp, err := c.client.Do(req)

	if err != nil {

		return nil, fmt.Errorf("http request: %w", err)
	}

	return resp, nil
}

// Executes JSON requests with the platform retry and error policy.
func (c *openAIClient) doJSON(
	ctx context.Context,
	transport openAITransport,
	model string,
	body, out any,
) error {

	if c.platform.normalizeModel != nil {

		model = c.platform.normalizeModel(model)
	}

	path, err := c.platform.pathFor(transport)

	if err != nil {

		return err
	}

	policy := c.platform.retry

	if policy.attempts <= 0 {

		policy.attempts = 1
	}

	var lastErr error

	for attempt := 0; attempt < policy.attempts; attempt++ {
		if attempt > 0 {
			if err := waitForRetry(
				ctx, policy.initialDelay, attempt-1,
			); err != nil {

				return err
			}
		}

		resp, err := c.postJSONPath(ctx, path, body)

		if err != nil {

			return err
		}

		if shouldRetry(policy, resp.StatusCode) {
			lastErr = fmt.Errorf(
				"%s returned status %d", c.errorName(transport),
				resp.StatusCode,
			)
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			continue
		}

		if resp.StatusCode >= 400 {

			return c.readHTTPError(resp, transport, model, true)
		}

		err = json.NewDecoder(resp.Body).Decode(out)
		_ = resp.Body.Close()

		if err != nil {

			return fmt.Errorf("decode response: %w", err)
		}

		return nil
	}

	return fmt.Errorf(
		"%s request failed with retryable status: %w",
		c.errorName(transport), lastErr,
	)
}

// Starts a stream request and maps non-success responses.
func (c *openAIClient) postStream(
	ctx context.Context,
	transport openAITransport,
	model string,
	body any,
) (*http.Response, error) {

	if c.platform.normalizeModel != nil {

		model = c.platform.normalizeModel(model)
	}

	path, err := c.platform.pathFor(transport)

	if err != nil {

		return nil, err
	}

	resp, err := c.postJSONPath(ctx, path, body)

	if err != nil {

		return nil, err
	}

	if resp.StatusCode >= 400 {

		return nil, c.readHTTPError(resp, transport, model, false)
	}

	return resp, nil
}

// Fetches and decodes JSON from a platform-relative path.
func (c *openAIClient) getJSON(
	ctx context.Context, path string, out any,
) error {
	headers := c.requestHeaders()

	if c.platform.contentTypeOnGet {

		headers.Set("Content-Type", "application/json")
	}

	url := strings.TrimRight(c.baseURL, "/") + path

	return fetchModelJSON(
		ctx, c.client, url, c.platform.name, out, headers,
	)
}

// Reports whether a status code should be retried.
func shouldRetry(policy openAIRetryPolicy, status int) bool {

	return (status >= 500 && policy.retryAll5xx) || policy.statusCodes[status]
}

// Returns the platform name used in transport errors.
func (c *openAIClient) errorName(transport openAITransport) string {

	if transport == openAITransportResponses {

		return c.platform.name + " responses"
	}

	return c.platform.name
}

// Reads and redacts an HTTP error response.
func (c *openAIClient) readHTTPError(
	resp *http.Response,
	transport openAITransport,
	model string,
	invalidKey bool,
) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	_ = resp.Body.Close()

	if invalidKey && resp.StatusCode == http.StatusUnauthorized &&
		c.platform.invalidKeyMessage != "" {

		return fmt.Errorf("%s", c.platform.invalidKeyMessage)
	}

	if c.platform.mapHTTPError != nil {

		return c.platform.mapHTTPError(
			resp.StatusCode, transport, model, data,
		)
	}

	return fmt.Errorf(
		"%s returned status %d: %s", c.errorName(transport),
		resp.StatusCode, redact.SecretString(string(data)),
	)
}

// Scans SSE messages until the handler stops or the stream ends.
func scanSSE(
	ctx context.Context,
	body io.ReadCloser,
	handle func(eventType, data string) bool,
) error {
	defer func() { _ = body.Close() }()
	stop := context.AfterFunc(ctx, func() {
		_ = body.Close()
	})
	defer stop()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), 1024*1024)
	eventType := ""
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "event: ") {
			eventType = strings.TrimPrefix(line, "event: ")
			continue
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if !handle(eventType, data) {

			return nil
		}
		eventType = ""
	}

	if err := scanner.Err(); err != nil && ctx.Err() == nil {

		return err
	}

	return nil
}

// Waits for the retry delay or context cancellation.
func waitForRetry(
	ctx context.Context, initial time.Duration, attempt int,
) error {
	delay := initial * time.Duration(1<<uint(attempt))
	timer := time.NewTimer(delay)
	defer timer.Stop()

	select {
	case <-ctx.Done():

		return ctx.Err()
	case <-timer.C:

		return nil
	}
}

// Applies OpenAI's 128-tool request limit.
func capOpenAITools(tools []ToolDef) []ToolDef {
	limit := openAIPlatformOpenAI.maxTools

	if len(tools) <= limit {

		return tools
	}

	slog.Warn("openai tool limit exceeded, dropping excess tools",
		"limit", limit,
		"requested", len(tools),
		"dropped", len(tools)-limit,
	)

	return tools[:limit]
}

// Normalizes a base URL before appending API paths.
func normalizeBaseURL(baseURL string) string {
	baseURL = strings.TrimSuffix(
		strings.TrimRight(baseURL, "/"), "/v1",
	)

	return baseURL
}

// Normalizes an Azure endpoint to the resource root so the
// /openai/v1 paths are appended exactly once. Accepts the endpoint
// with or without the documented /openai/v1 suffix.
func normalizeAzureBaseURL(baseURL string) string {
	baseURL = strings.TrimRight(baseURL, "/")
	for _, suffix := range []string{"/openai/v1", "/openai", "/v1"} {
		if strings.HasSuffix(baseURL, suffix) {
			baseURL = strings.TrimSuffix(baseURL, suffix)

			break
		}
	}

	return strings.TrimRight(baseURL, "/")
}

// Returns an HTTP error mapper bound to a platform name.
func newOpenAIPlatformHTTPError(
	platform string,
) func(int, openAITransport, string, []byte) error {

	return func(
		status int,
		transport openAITransport,
		model string,
		body []byte,
	) error {
		if transport == openAITransportResponses {

			return fmt.Errorf(
				"%s responses returned status %d: %s",
				platform, status, redact.SecretString(string(body)),
			)
		}

		return openAIHTTPError(platform, status, model, body)
	}
}

// Adds guidance for unsupported reasoning-effort errors.
func openAIHTTPError(
	platform string, status int, model string, body []byte,
) error {
	raw := redact.SecretString(string(body))

	if status == http.StatusBadRequest {

		var payload struct {
			Error struct {
				Message string `json:"message"`
				Param   string `json:"param"`
			} `json:"error"`
		}
		if json.Unmarshal(body, &payload) == nil &&
			payload.Error.Param == "reasoning_effort" &&
			strings.Contains(
				strings.ToLower(payload.Error.Message),
				"function tools with reasoning_effort are not supported",
			) {

			return fmt.Errorf(
				"%s: model %q cannot call tools on "+
					"/v1/chat/completions; use openai.api: responses "+
					"or reasoning_effort none when supported; provider error: %s",
				platform, model, raw,
			)
		}
	}

	return fmt.Errorf("%s returned status %d: %s", platform, status, raw)
}
