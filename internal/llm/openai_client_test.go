package llm

import (
	"net/http"
	"testing"
	"time"
)

// Checks retryable status codes for each platform policy.
func TestShouldRetry_PlatformPolicies(t *testing.T) {
	tests := []struct {
		name     string
		platform openAIPlatform
		status   int
		want     bool
	}{
		{name: "OpenAI rate limit", platform: openAIPlatformOpenAI,
			status: http.StatusTooManyRequests, want: true},
		{name: "OpenAI server error", platform: openAIPlatformOpenAI,
			status: http.StatusBadGateway, want: true},
		{name: "OpenAI other server error", platform: openAIPlatformOpenAI,
			status: http.StatusNotImplemented},
		{name: "OpenRouter server error", platform: openRouterPlatform,
			status: http.StatusInternalServerError, want: true},
		{name: "OpenRouter rate limit", platform: openRouterPlatform,
			status: http.StatusTooManyRequests},
		{name: "Zen server error", platform: opencodeZenPlatform,
			status: http.StatusInternalServerError, want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldRetry(tc.platform.retry, tc.status); got != tc.want {
				t.Errorf("want retry %t, got %t", tc.want, got)
			}
		})
	}
}

// Checks an empty key still emits the configured auth scheme.
func TestOpenAIClient_EmptyAPIKeyAuthorizationHeader(t *testing.T) {
	client := newOpenAIClient(
		openAIPlatformOpenAI, "https://example.test", "", time.Second, nil,
	)

	if got := client.requestHeaders().Get("Authorization"); got != "Bearer " {
		t.Errorf("want empty bearer auth, got %q", got)
	}
}

// Checks platform paths, auth headers, model IDs, and transport support.
func TestOpenAIPlatforms_DescriptorContracts(t *testing.T) {
	tests := []struct {
		name          string
		platform      openAIPlatform
		transport     openAITransport
		path          string
		model         string
		wantModel     string
		wantResponses bool
	}{
		{
			name:          "openai chat",
			platform:      openAIPlatformOpenAI,
			transport:     openAITransportChat,
			path:          "/v1/chat/completions",
			model:         "gpt-6-luna",
			wantModel:     "gpt-6-luna",
			wantResponses: true,
		},
		{
			name:          "openai responses",
			platform:      openAIPlatformOpenAI,
			transport:     openAITransportResponses,
			path:          "/v1/responses",
			model:         "gpt-6-astra",
			wantModel:     "gpt-6-astra",
			wantResponses: true,
		},
		{
			name:          "openrouter chat",
			platform:      openRouterPlatform,
			transport:     openAITransportChat,
			path:          "/v1/chat/completions",
			model:         "openai/gpt-4o",
			wantModel:     "openai/gpt-4o",
			wantResponses: true,
		},
		{
			name:          "openrouter responses",
			platform:      openRouterPlatform,
			transport:     openAITransportResponses,
			path:          "/v1/responses",
			model:         "openai/gpt-4o-mini",
			wantModel:     "openai/gpt-4o-mini",
			wantResponses: true,
		},
		{
			name:          "opencode zen model",
			platform:      opencodeZenPlatform,
			transport:     openAITransportChat,
			path:          "/v1/chat/completions",
			model:         "opencode/claude-sonnet-4-6",
			wantModel:     "claude-sonnet-4-6",
			wantResponses: true,
		},
		{
			name:          "opencode zen responses",
			platform:      opencodeZenPlatform,
			transport:     openAITransportResponses,
			path:          "/v1/responses",
			model:         "opencode/gpt-6.2-astra",
			wantModel:     "gpt-6.2-astra",
			wantResponses: true,
		},
		{
			name:          "opencode go model",
			platform:      opencodeZenPlatform,
			transport:     openAITransportChat,
			path:          "/v1/chat/completions",
			model:         "opencode-go/gpt-6-luna",
			wantModel:     "gpt-6-luna",
			wantResponses: true,
		},
		{
			name:          "opencode go responses",
			platform:      opencodeZenPlatform,
			transport:     openAITransportResponses,
			path:          "/v1/responses",
			model:         "opencode-go/gpt-6.2-astra",
			wantModel:     "gpt-6.2-astra",
			wantResponses: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path, err := tc.platform.pathFor(tc.transport)
			if err != nil {
				t.Fatalf("pathFor: %v", err)
			}
			if path != tc.path {
				t.Errorf("want path %q, got %q", tc.path, path)
			}
			if got := tc.platform.normalizeModel(tc.model); got != tc.wantModel {
				t.Errorf("want model %q, got %q", tc.wantModel, got)
			}

			client := newOpenAIClient(
				tc.platform, "https://example.test", "test-key",
				time.Second, nil,
			)
			headers := client.requestHeaders()
			if got := headers.Get(tc.platform.authHeader); got != "Bearer test-key" {
				t.Errorf("want bearer auth, got %q", got)
			}
			if got := tc.platform.supports(openAITransportResponses); got !=
				tc.wantResponses {
				t.Errorf("want Responses support %t, got %t",
					tc.wantResponses, got)
			}
			if !tc.wantResponses {
				if _, err := tc.platform.pathFor(
					openAITransportResponses,
				); err == nil {
					t.Error("want unsupported Responses transport")
				}
			}
		})
	}
}
