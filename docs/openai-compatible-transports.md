# OpenAI-compatible transports

Shmorby models each backend as a **platform** preset plus a **transport**
dialect. The user-facing `provider:` value selects the platform; the
`<provider>.api` setting selects the transport.

| Platform (`provider:`) | Chat Completions | Responses | Base path |
|-|-|-|-|
| OpenAI (`openai`) | yes | yes | `/v1/...` |
| Azure v1 (`openai`, `platform: azure`) | yes | yes | `/openai/v1/...` |
| OpenRouter (`openrouter`) | yes | yes | `/api/v1/...` |
| OpenCode Zen/Go (`opencode_zen`) | yes | yes | `/zen/v1/...` |
| Ollama (`ollama`) | native API | no | `/api/chat` |

`api: auto` picks a transport per model; `api: chat` and `api: responses`
force one. Invalid values fail at startup. Both transports support
streaming and non-streaming requests on every listed platform except
Ollama, which stays on its native API.

## Transport resolution

Shmorby resolves the transport in this order, first match wins:

1. An exact `models.<id>.api` override, keyed by the user-facing
   model ID including any vendor or route prefix.
2. The provider `api` setting (`openai`, `openrouter`, or
   `opencode_zen`) when set to `chat` or `responses`.
3. The platform's model capability table for `api: auto`.
4. The platform default, Chat Completions, for unknown models.

Unknown models therefore use Chat Completions. They are never probed
and capabilities are never inferred across platforms. If the resolved
transport cannot support the request (for example tools on a
Responses-only model forced to Chat), Shmorby fails before HTTP with
an error naming the model, transport, and remedy.

## Implementation layout

- `openai_client.go` owns HTTP execution, auth/headers, retry policy,
  redaction, and shared errors.
- `openAIPlatform` descriptors define paths, tool caps, model-ID
  normalization, and supported transports.
- `openai_compat.go` maps Chat Completions and its SSE events;
  `openai_responses.go` maps Responses and its SSE events.
- `openai.go`, `openrouter.go`, and `opencode_zen.go` keep the public
  provider constructors and only select the platform, transport, and
  model. `NewProvider`, `llm.Provider`, `ChatRequest`, and `ChatResponse`
  are unchanged.

## Azure OpenAI v1

Azure uses the existing OpenAI provider and `openai.base_url` setting:

```yaml
provider: openai
model: my-deployment
openai:
  platform: azure
  base_url: https://my-resource.openai.azure.com/openai/v1
  api_key: ...
  auth: api_key
  api: auto
```

- `openai.base_url` may be the resource endpoint or include `/openai/v1`;
  the suffix is normalized before a transport path is appended.
- Model IDs are deployment names and are sent unchanged. Set `model` or
  use `/model` with the deployment name.
- `openai.auth` selects auth explicitly:
  - `api_key` (default for Azure) sends the `api-key` header.
  - `bearer` sends `Authorization: Bearer` using a pre-issued Entra
    token from `openai.api_key` or `openai.api_key_env`.
- The v1 preset never sends a dated `api-version` query parameter.
- Older Azure API versions and preview endpoints that require
  `api-version` are not supported by this preset.
- Automatic Entra token acquisition and refresh is not implemented.
- Azure's model endpoint does not report a context window. For a
  deployment name that is not a known OpenAI model ID, set
  `models.<deployment>.context_window` (and optionally
  `max_output_tokens`) or shmorby falls back to
  `context.fallback_context_window`.

## Responses request mapping

| Internal | Responses |
|-|-|
| `ChatRequest.System` | `instructions` |
| user text | `input` item with `input_text` |
| user images | `input_image` data URL |
| assistant tool calls | `function_call` item |
| tool result | `function_call_output` item |
| `MaxTokens` | `max_output_tokens` |
| reasoning effort | `reasoning.effort` |

Every Responses request sends `store: false`. Responses function tools
explicitly send `strict: false` so tool-schema behavior matches Chat
Completions.

## Tests

Transport behavior is covered with `httptest` fixtures for both
streaming and non-streaming modes. Tests never use provider credentials
or make live network calls.
