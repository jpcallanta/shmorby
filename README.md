# Shmorby

Shmorby is an AI sysadmin agent that operates infrastructure via shell,
SSH, sudo, and AWS CLI commands. It handles deployment, configuration,
monitoring, and diagnostics — like a senior SRE you can talk to.

> **⚠️ Read [NOTICE.md](NOTICE.md) before use.** Shmorby can execute arbitrary
> commands on your systems. The author(s) are not liable for damage, data loss,
> or security breaches.
>
> See [SAFETY.md](SAFETY.md) for durability, approval, audit, and redaction
> guarantees and limits.

## Requirements

| Requirement | Notes |
|-------------|-------|
| Go 1.25+ | For building from source (`./install.sh` requires 1.26+) |
| Linux/macOS | Supported (x86_64, arm64) |
| Windows 10/11 | Experimental (amd64, arm64); Windows Terminal recommended |
| LLM provider | One of: Ollama (local, free), OpenAI, OpenRouter, OpenCode Zen |

## Quick start

### Bootstrap installer

```bash
# Linux / macOS
git clone https://github.com/pwnderpants/shmorby
cd shmorby
./install.sh  # deps, build, install to ~/.local/bin, pull embedding
shmorby --model llama3.2  # needs the printed bin dir on PATH
```

```powershell
# Windows (PowerShell 5.1+)
git clone https://github.com/pwnderpants/shmorby
cd shmorby
Set-ExecutionPolicy -Scope Process -ExecutionPolicy Bypass
.\install.ps1  # deps, build, install, pull embedding
.\bin\shmorby.exe --model llama3.2
# Requires mingw for CGO: choco install mingw
```

Or build from source and run directly (below). Direct builds do not
create the data directory, and the first run needs it for the log file:
`mkdir -p ~/.local/share/shmorby` (or `$XDG_DATA_HOME/shmorby`) on
Unix, `New-Item -ItemType Directory -Force "$env:LOCALAPPDATA\shmorby"`
on Windows. The installers create it for you.

### With Ollama (local, free)

```bash
# 1. Install and start Ollama
curl -fsSL https://ollama.com/install.sh | sh
ollama pull llama3.2
ollama serve &

# 2. Build and run shmorby
git clone https://github.com/pwnderpants/shmorby
cd shmorby
go build -o shmorby ./cmd/shmorby
./shmorby --model llama3.2

# 3. Type a task
# ❯ check disk usage on this host
```

> **Note:** Quantized local models (e.g. `llama3.2`) may lack the
> accuracy and reasoning ability needed for reliable sysadmin tasks.
> For best results, use a flagship LLM via OpenAI or Opencode Zen.

### With OpenAI

```yaml
# shmorby.yaml
provider: openai
model: gpt-5.6-sol
openai:
  api_key: sk-proj-...
```

```bash
go build -o shmorby ./cmd/shmorby
./shmorby
```

### With OpenRouter

```yaml
# shmorby.yaml
provider: openrouter
model: openai/gpt-4o
openrouter:
  api_key: sk-or-...
```

```bash
go build -o shmorby ./cmd/shmorby
./shmorby
```

## Provider setup

### Ollama

| | |
|-|-|
| Config value | `ollama` |
| API key | _none_ (runs locally) |
| Default URL | `http://127.0.0.1:11434` |
| Model | _none_ — set `model` in config or pass `--model` |
| Note | Ollama must be running (`ollama serve`) |

### OpenAI

| | |
|-|-|
| Config value | `openai` |
| API key | `openai.api_key` in YAML |
| Recommended | `gpt-5.6-sol`/`terra`/`luna` |
| Other | `gpt-6*`, `gpt-5.4`, `gpt-5.4-mini`, `gpt-4.1`, `o3`, `o4-mini` |
| Azure | `openai.platform: azure` with `openai.base_url` |
| Azure auth | `openai.auth`: `api_key` (default) or `bearer` |
| API | `openai.api`: `auto` (default), `chat`, or `responses` |
| Tools limit | 128 per request (OpenAI hard cap); excess tools are dropped |

> OpenAI's APIs reject requests with more than 128 tools. When more
> are registered (e.g. many MCP servers), Shmorby keeps the first 128
> (built-in tools before MCP tools) and logs a warning. Disable unused
> MCP servers for full coverage.

```yaml
provider: openai
model: gpt-5.6-sol
openai:
  api: auto
  api_key: sk-proj-...
  reasoning_effort: ""  # optional global override
  timeout: 120

# Optional per-model override takes precedence over the global value.
models:
  gpt-6-astra:
    reasoning_effort: high
    api: responses  # optional per-model transport override
```

With `api: auto`, Shmorby uses Responses for models that require it
(e.g. GPT-6 Astra and GPT-6.1/6.2) and Chat Completions otherwise.
GPT-5.4/5.5/5.6 and GPT-6 Sol/Luna tool calls on Chat Completions send
`reasoning_effort: none` automatically. Set `reasoning_effort` globally
or under `models.<id>` to override that default. Use a Responses model (or
`api: responses`) when overriding to a non-`none` effort with tools.
`api: responses` selects Responses for every OpenAI model; `api: chat`
forces Chat Completions and
fails before a request when tools are used with a Responses-only model.
A `models.<id>.api` value overrides both `openai.api` and the model
capability table; the key must be the exact user-facing model ID.
Azure deployments or compatible gateways that do not expose
`/v1/responses` should use `api: chat` with a model that supports tools
on Chat Completions. Responses requests always include `store: false`
and send `strict: false` for function tools.

| OpenAI model family | `api: auto` tool transport |
|---|---|
| GPT-5.4/5.5/5.6, GPT-6 Sol/Luna | Chat Completions (`none` effort) |
| GPT-6 Astra/Cyber, GPT-6.1 and GPT-6.2 | Responses |
| Other supported models | Chat Completions (provider default) |

Invalid `api` or `reasoning_effort` values fail at startup. In the TUI,
the model selector offers reasoning effort choices only when the selected
provider/model supports them; per-model choices persist under
`models.<id>.reasoning_effort`. `/context model` shows the resolved transport
and tool capability, and
switching to a model that cannot call tools on the current transport
prints a warning.

Azure OpenAI v1 uses the same provider and transport settings. Set
`openai.platform: azure` and point `openai.base_url` at the resource
endpoint, with or without the `/openai/v1` suffix:

```yaml
provider: openai
model: my-deployment
openai:
  platform: azure
  base_url: https://my-resource.openai.azure.com/openai/v1
  api_key: ...
  auth: api_key       # api_key (default) or bearer
  api: auto
```

The deployment name is sent unchanged as the model ID, so `model` or
`/model` must name the deployment. Chat Completions uses
`/openai/v1/chat/completions`; Responses uses
`/openai/v1/responses`. The v1 preset never sends a dated
`api-version` query parameter. `auth: bearer` sends a pre-issued Entra
access token from `openai.api_key` or `openai.api_key_env`; automatic
Entra token acquisition and refresh is not implemented. Older Azure
API versions and preview endpoints that require `api-version` are not
supported by this preset. See
[docs/openai-compatible-transports.md](docs/openai-compatible-transports.md)
for the full platform and transport matrix.

Azure's model endpoint does not report a context window. For a
deployment name that is not a known OpenAI model ID, set
`models.<deployment>.context_window` (and optionally
`max_output_tokens`) or shmorby falls back to
`context.fallback_context_window`.

### OpenRouter

| | |
|-|-|
| Config value | `openrouter` |
| API key | `openrouter.api_key` in YAML |
| Models | Any [OpenRouter model](https://openrouter.ai/models) |
| API | `openrouter.api`: `auto` (default), `chat`, or `responses` |

`api: auto` (default) keeps Chat Completions because OpenRouter text
models advertise both transports; set `api: responses` to use the
stateless Responses API at `/api/v1/responses`. Requests preserve full
`vendor/model` IDs and always send `store: false`; `previous_response_id`
is never sent. Both Chat Completions and Responses support streaming.
Per-model `models.<id>.reasoning_effort` applies to Responses requests,
and `models.<id>.api` overrides `openrouter.api` for that model.

### OpenCode Zen

| | |
|-|-|
| Config value | `opencode_zen` |
| API key | `opencode_zen.api_key` in YAML |
| Default URL | `https://opencode.ai/zen` |
| API | `opencode_zen.api`: `auto` (default), `chat`, or `responses` |
| Models | `opencode/<model>` for Zen; `opencode-go/<model>` for Go |

The TUI Platform pane exposes `opencode-go` as a route choice alongside
`opencode_zen`. Both use the `opencode_zen` config provider; the model ID
prefix preserves the selected route. In the TUI,
`/platform opencode-go` selects Go; the REPL accepts provider names only.

With `api: auto`, Shmorby uses the Responses API for models that
require it (for example GPT-6.2 Astra) and Chat Completions otherwise.
`api: responses` forces Responses for every model; `api: chat` keeps
the existing Chat Completions behavior. `opencode/` and
`opencode-go/` prefixes are stripped from the model ID, and Go models
use the `/zen/go` endpoint. Go requests require `X-Opencode-Session`;
a missing session ID fails before the request. Responses requests
always include `store: false`. Both Chat Completions and Responses
support streaming. Per-model `models.<id>.reasoning_effort` is sent as
`reasoning.effort` on Zen/Go Responses requests; `openai.reasoning_effort`
does not apply. `models.<id>.api` overrides `opencode_zen.api` for that
model. With `api: chat`, tools on a Responses-only model fail before
HTTP and model info reports tools unsupported. Invalid per-model effort
or transport values fail at startup.

## Configuration

Shmorby loads config with layered precedence (later wins):

1. `/etc/shmorby/config.yaml` (Unix) or `%ProgramData%\shmorby\config.yaml`
   (Windows) — skipped if missing
2. `~/.config/shmorby/config.yaml` or `$XDG_CONFIG_HOME/shmorby/config.yaml`
   (Unix) or `%APPDATA%\shmorby\config.yaml` (Windows) — skipped if missing
3. `--config` flag (error if set but missing)
4. `./shmorby.yaml` in current directory
5. CLI flags (`--provider`, `--model`, `--agent` — always win)

See [`examples/shmorby.yaml`](examples/shmorby.yaml) (Unix) and
[`examples/shmorby.windows.yaml`](examples/shmorby.windows.yaml)
(Windows) for the full reference.

Windows paths (via `internal/xdg/dirs_windows.go`):

| Concept | Path |
|---------|------|
| User config | `%APPDATA%\shmorby\config.yaml` |
| System config | `%ProgramData%\shmorby\config.yaml` |
| User data | `%LOCALAPPDATA%\shmorby\` |
| Workdir | `%LOCALAPPDATA%\shmorby\workdir` |
| Vectors | `%LOCALAPPDATA%\shmorby\vectors\` |
| Ledger | `%LOCALAPPDATA%\shmorby\ledger.json.age` / `ledger.key` / `ledger.lock` |

User data includes `memory.db`, `audit.db`, `sessions.db`,
`shmorby.log`, `ledger.json.age`, `ledger.key`, `ledger.lock`.

### CLI flags

```
shmorby [flags]

--validate              Validate config and exit
--provider string       LLM provider: openrouter, opencode_zen, openai, ollama
                        (empty = config value; config default "ollama")
--model string          Model name (no default; set here or in config)
--config string         Config file path
--scope-file string     Operational context markdown (SCOPE.md)
--agent string          Agent mode: operate, diagnose, chat, code
                        (empty = `agent.default`, default "operate")
--system-prompt-file string  Override system prompt file
--no-tui                Disable TUI, use plain stdin/stdout REPL
--log-level string      Log level: debug, info, warn, error (default "info")
-c, --continue          Resume the most recent session for this directory
-s, --session string    Resume a specific session by id

Subcommands:
  config get <path>       Print an effective config value [--origin]
  config set <path> <val> Validate and persist a config value
  config unset <path>     Remove a config override
  config path             Print the selected config file
  config migrate          Merge missing config fields from defaults
                          (exhaustive: --dry-run lists every absent
                          enabled=false and non-empty default)
  config show             Print default config as YAML (matches migrate)
  config validate         Validate a config file
  audit list              List audit entries with optional filters
  audit get <id>          Show a single audit entry with output
  audit session <id>      Show all audit entries for a session
  audit export            Export audit entries (json or csv)
  audit vacuum            Archive and remove old audit entries
  audit stats             Show audit DB statistics
  audit verify            Verify the audit hash chain
  session list            List persisted sessions (current directory)
  session show <id>       Show session metadata or full transcript
  session rm <id>         Archive a session (--force deletes rows)
  session prune           Apply session retention policy
  session executions      List executions; --reconcile stale rows
  ledger list             List encrypted environment ledger sections
  ledger get <section>    Print a ledger section as JSON
  ledger set <section>    Replace a ledger section with JSON
  ledger delete <section> Remove a ledger section
  doctor [--config path]  Run self-diagnostics and report tool health
```

### Runtime configuration updates

`/set <path> <value>` and `shmorby config set <path> <value>` use the
same config-key registry. Every YAML config key is accepted: values that
can be updated safely take effect immediately; other values are saved and
reported as `restart to apply`. Maps and objects accept inline YAML, for
example `/set --yaml mcp.servers.db '{command: npx, args: ["-y", pkg]}'`.

Interactive changes persist to the selected YAML source. The target order
is `--config`, an existing `./shmorby.yaml`, then the user config file;
`--file` selects a specific file. The system config is never modified.
Writes patch only the selected YAML path, preserving unrelated comments
and formatting. They are atomic, serialized across processes, and reject
stale edits to the same key unless `--force` is used. A failed disk write
leaves a live change in place and reports `applied; NOT saved`.

Use `/set --session <path> <value>` for a session-only value, `/unset
<path>` to remove an override, and `shmorby config get <path> --origin`
to inspect the effective value and its source. Literal secrets are not
persisted by `/set` unless `/set --save apikey <value>` is explicit;
`shmorby config set` is itself an explicit save. Secret values are omitted
from help, audit, and config-update events, and secret-bearing files are
restricted to mode `0600`.

Provider, model, and agent changes also update session metadata. New
sessions use YAML defaults; resumed sessions prefer their saved metadata.
Configuration remains in YAML. SQLite is still used for session,
execution, approval, audit, and memory data.

### Self-diagnostics (`shmorby doctor`)

Preflight checks for external and internal dependencies; `shmorby doctor`
runs all on demand and prints a table:

```
CHECK          STATUS   DURATION  DETAILS
------------------------------------------------------------
local-exec     ok            4ms  exec echo ok
sudo           ok            8ms  password prompt available (not validated)
ssh            ok            2ms  ssh client present
provider       ok           18ms  ollama http://127.0.0.1:11434 -> 200
webfetch       ok           45ms  GET https://example.com/ -> 200
aws            missing       1ms  aws CLI not found in PATH
memory-sqlite  ok           12ms  /home/user/.local/share/shmorby/memory.db (2.1MB)
memory-ollama  ok           25ms  /api/embed -> 200 (768-dim)
ledger          ok            3ms  /home/user/.local/share/shmorby/ledger.json.age (4 entries)
audit-sqlite   ok            8ms  /home/user/.local/share/shmorby/audit.db (156 entries)
config          ok            1ms  /home/user/.config/shmorby/config.yaml
xdg             ok            0ms  data/config all writable
------------------------------------------------------------
```

**External checks**: local exec, sudo, ssh client, provider API
reachability, web fetch, and aws CLI.

**Internal checks**:
- `memory-sqlite` — SQLite memory DB integrity (`PRAGMA integrity_check`),
  read/write probe, file size. Skipped (ok) when no path configured or DB
  not yet created.
- `memory-ollama` — Ollama `/api/embed` endpoint probe (independent of the
  generic `/api/tags` provider check). Only runs when the memory
  embedding provider is `ollama`; skipped otherwise.
- `ledger` — Encrypted ledger file presence, permissions (must be `0600`
  on Unix; Windows relies on inherited ACLs), decryptability, and entry
  count. No secrets are exposed in output.
- `audit-sqlite` — SQLite audit DB integrity, entry count, file size.
  Skipped (ok) when no path configured or DB not yet created.
- `config` — Validates the selected file against the config schema,
  reports a missing `provider` as degraded, and surfaces an unset `model`
  or missing default-backed fields as informational. Missing fields include
  a `shmorby config migrate` hint.
- `xdg` — `$XDG_DATA_HOME` and `$XDG_CONFIG_HOME` (with `~/.local/share`
  and `~/.config` fallbacks) all exist and are writable.

Use `shmorby doctor --config <path>` to inspect a non-default config.
Schema errors, including unknown top-level keys and invalid sudo
authentication, are reported by the `config` check. Missing
default-backed fields are informational and do not degrade the check.

Degraded tooling is also surfaced as a structured diagnostic at the top
of agent responses (`> ⚠ degraded tooling detected — run ` + "`shmorby doctor`" + ` for details`) via `internal/health.Degraded{Tool, Reason, Duration}` wrapping `OSExecutor.Run`, `SSHTool.Run`, `AWSTool`, and web tools. `context.DeadlineExceeded` → `timeout`, auth failures → `auth/creds`, etc. Thin wrapper; no behavior change to successful paths.

### Config migrate (exhaustive backfill)

`shmorby config migrate --dry-run --file <path>` reports every absent
default as `+ <dotted.path>` (sorted, `enabled=false` included) and
exits 0; when up-to-date it prints “No missing fields — config is up
to date.” `migrate --file <path>` preserves comments and permissions
(atomically via `*.tmp` + `os.Rename`, `MkdirAll 0755`) and produces a
`ValidateFile`-clean YAML that round-trips. Empty files are treated as
a blank mapping (not `null`). Unknown user keys are preserved. Type
mismatches (user scalar vs default mapping, e.g. `tools: "oops"`) are
surfaced as `+ <path> (type mismatch: expected mapping)` via
`--dry-run` instead of silent ignore. The legacy `tui.navigation` section
is renamed to `tui.nav`; custom legacy values are retained unless the
current key already has a non-default value.

Zero-value handling: `enabled=false` is intentionally injected so
`migrate` and `config show` agree; empty `api_key`, `models: {}`,
`permission.presets: []` etc. remain omitted intentionally (see
`internal/config/migrate.go:filterZeroValues` and
`examples/shmorby.yaml`).

### Additional config sections

See [`examples/shmorby.yaml`](examples/shmorby.yaml) for:

| Section | Purpose |
|---------|---------|
| `memory` | SQLite + vectors, embedding, auto-capture, context budget |
| `context` | Token estimation, compression, offload-to-memory |
| `models` | Per-model context, output, effort, and vision overrides |
| `tui` | Theme, theme files, glamour, logs, navigation, status labels |
| `tools.websearch` | Web search via SearXNG/Exa (disabled by default) |
| `tools.webfetch` | URL fetching for page content (disabled by default) |
| `mcp` | MCP servers; one entry per server, tools as `<server>_<tool>` |
| `audit` | SQLite audit records, delivery mode, and integrity chain |
| `session` | Conversation persistence, resume, retention (see below) |
| `ledger` | Encrypted environment ledger; agent tools + context injection |
| `code` | Project root anchoring for file and search tools |

### Theming

Built-in themes: `catppuccin-mocha` (default), `catppuccin-latte`,
`catppuccin-frappe`, `catppuccin-macchiato`, `minimal`.

Custom themes come from external theme files listed under
`tui.theme_files`. Each file can define any number of named themes,
and `tui.theme` selects one by name:

```yaml
tui:
  theme: nord
  theme_files:
    - ~/.config/shmorby/themes.yaml
```

Theme file format — each theme is a palette of hex colors in
`#rrggbb` form; all 25 palette roles are required (see the `Palette`
type in `internal/tui/theme.go` for the full role list):

```yaml
themes:
  nord:
    base: "#2e3440"
    mantle: "#292e39"
    surface0: "#3b4252"
    # ... all 25 roles required ...
    text: "#eceff4"
    mauve: "#81a1c1"
    rosewater: "#d8dee9"
```

Missing or invalid theme files fail at startup with an error naming
the file and theme; without `theme_files`, behavior is unchanged.
Paths starting with `~/` are expanded to your home directory; other
paths (including Windows `%VAR%` forms) are used literally.

### Image paste (clipboard)

`Ctrl+V` pastes an image from the system clipboard into the input
when one is present (otherwise it pastes text as before). A chip
above the input shows the staged attachment (`[📎 image 1920x1080
PNG 412 KiB — ⚠ sent to provider (esc removes)]`); `esc` removes it.
On send, the image is included in the user turn if the active model
supports vision; images over 20 MiB are rejected.

Vision support is resolved per model: a `models.<name>.
supports_vision` config override always wins, otherwise a
conservative known-model heuristic decides (OpenAI `gpt-4o*`,
`gpt-4.1*`, `gpt-5*`, `o3`, `o4-mini`, `claude-*`, `gemini-*`,
Ollama vision models like `llava*`, `qwen2.5vl*`, `qwen3vl*`,
`minicpm-v*`). Unknown models refuse image input — set the override
to enable it. Ollama also reads the model's `capabilities` from
`/api/show`; OpenCode Zen endpoints return no capability metadata, so
vision there comes from a maintained exact-ID list (`mimo-v2.5`,
`mimo-v2.5-free`, `deepseek-v4-flash-vision-exp` — note
`mimo-v2.5-pro` does not accept image input). Sending to a
non-vision model fails before any request with a message pointing at
`/model`.

> **Privacy note:** screenshots frequently contain secrets
> (dashboards, tokens, hostnames). The redaction pipeline only
> covers text — image pixels are sent verbatim to the provider.

Attached images are persisted per session as content-addressed files
under `~/.local/share/shmorby/images/<session-id>/` (`0600` files in
`0700` directories) and re-attached when the session is resumed; the
database only stores the file path. Platform note: image paste uses
`golang.design/x/clipboard` — macOS uses cgo, Windows needs no cgo,
and Linux requires X11 (native Wayland compositors must run
XWayland).

### Session persistence

Conversations are saved continuously (write-through, SQLite at
`session.db_path`, default `~/.local/share/shmorby/sessions.db`) so
they survive exits and crashes, and can be resumed. On program exit
(`/quit`, Ctrl+C, SIGTERM), session metadata is flushed to the store
so runtime changes (e.g. `/model`, `/agent`, `/platform`) persist even
without a subsequent turn.

```
shmorby -c                 # resume most recent session for this directory
shmorby -s <id>            # resume a specific session
shmorby session list       # root sessions for the current directory
shmorby session show <id> --messages
shmorby session rm <id>    # archive; --force deletes rows
shmorby session prune      # apply retention_days / max_sessions
shmorby session executions # recent tool executions
shmorby session executions --reconcile --kill
```

Sessions are scoped to their working directory: resuming a session
started elsewhere chdirs back to it (and says so) before anything
else starts. The resumed conversation keeps the same session id, so
`shmorby audit session <id>` spans restarts. Only the message history
is restored — system prompt, scope, memory and ledger context are
rebuilt fresh at startup. A session interrupted mid-turn restores to
the last complete turn (dangling tool calls are dropped). With
`session.enabled: false` nothing is written and the resume flags
error cleanly. Retention cleanup (`session prune`) is manual in v1
— run it directly or from cron; sessions written in the last 5
minutes are always skipped as possibly in use.

### Execution safety

Each user submission carries a client-generated input ID. A repeated
submission with the same ID returns the persisted assistant reply
instead of appending another user message or assistant turn. The ID
is stored in the transcript and in the audit chain. Each tool call
gets a durable execution row before permission evaluation and before
the command starts. Execution IDs and lifecycle statuses
(`pending_approval`, `denied`, `running`, `succeeded`, `failed`,
`cancel_requested`, `cancelled`, `timed_out`, `kill_failed`,
`orphaned`, `unknown`) live in `sessions.db`.

Cancellation targets an execution ID (`/cancel <id>` in the TUI and
REPL). A cancellation is recorded as `cancel_requested`, then becomes
`cancelled` only after the process group is confirmed gone. If the
group is still alive, the row becomes `kill_failed` with the PID and
diagnostic instead of pretending the command stopped.

Each row stores redacted arguments, a canonical argument hash, the
transcript input ID, tool-call ID, and output reference. Tool output
is written to a separate `execution_output` table in bounded chunks
(32 KiB pages, 1 MiB total), so large output is paginated instead of
bloating the execution row. Audit entries include the transcript
input ID, tool-call ID, and execution ID; permission decisions also
link any approval ID. Every tool call records a permission decision,
including policy allows, defaults, and calls covered by allow-all.
The `decision_source` values include `tool_allow`, `tool_deny`,
`tool_not_found`, `rule_allow`, `rule_deny`, `human_allow`,
`human_deny`, `allow_all`, `default_allow`, `timeout_deny`, and
`audit_failure`. `shmorby audit list --execution <id>` filters entries;
`--approval <id>` lists a permission decision by approval, and
`--decision <allow|allow_all|deny>` filters by decision. The TUI
lists durable rows with `/executions` (optionally `all` or a status)
rather than relying only on in-memory events. Interactive permission
requests and decisions are stored synchronously in the
`approvals` table in `sessions.db` and linked to their execution ID.
A prompt expires after five minutes and denies the execution; pending
requests from a previous process are marked expired and denied at
startup. Approval records capture the decision (`once`, `always`, or
`reject`), scope, local approver, and decision source.

Execution rows record the owning shmorby process and the command's
process start identity. Parent-death signals are intentionally not
used because Go can deliver them while shmorby is still alive. The
startup reconciler turns stale `running` rows into `orphaned` (live,
identity-verified process group) or `unknown` (no verifiable live
group), never `succeeded`. It skips rows owned by a live shmorby
instance and refuses to mark or kill a PID whose identity changed.
Run `shmorby session executions --reconcile` to inspect and reconcile,
and add `--kill` to terminate verified orphaned process groups on this
host.

### Durable audit delivery and integrity

The audit hash chain assigns a monotonic sequence to each persisted audit
record and hashes its canonical JSON payload together with the previous row's
hash. Critical approval and execution lifecycle events are written
synchronously. On SIGINT/SIGTERM, buffered best-effort records are flushed
before shutdown.

Set `audit.delivery` to `required` to fail closed: Shmorby refuses to start if
the audit store is unavailable, and an operation does not start if a pre-action
critical audit write fails. Post-action audit failures are returned as
errors. `best_effort` (the default) preserves asynchronous output logging;
when its buffer or store cannot accept a row, that row is counted and
reported in the log. `audit.async_buffer_size` controls that buffer.

Run `shmorby audit verify` to verify the full chain, or pass `--from <seq>` and
`--to <seq>` to verify an inclusive range. The command reports the first invalid
sequence. Existing databases are migrated additively; records created before
the chain was introduced do not have retroactive integrity protection. Audit
vacuum removes query-table rows but retains the chain history; captured
stdout/stderr are represented by hashes in the chain rather than copied there.

**Threat model:** the chain detects accidental or casual changes to chained
rows, including edits, removals, reordering, and broken links. Source-table
rows are cross-checked while present, but deletions from those tables are
not flagged because `audit vacuum` intentionally removes old records; the
chain rows themselves are retained. The chain does not prevent modification.
An attacker with write access to the database can rewrite the rows and
recompute the chain; no external key, signature, or append-only remote copy
anchors the history. Protect the database and its backups with the same
access controls as other sensitive operational data.

> **Privacy note:** everything persisted is first run through the
> same secret redaction as `audit`/`memory` (keys, tokens,
> passwords), but sessions still contain redacted-but-otherwise-raw
> operational history: hostnames, paths, and command output.
> `sessions.db` is created `0600`; treat it as sensitive. Attached
> clipboard images are stored verbatim next to the database (see
> "Image paste" above) and are never redacted — pixels cannot be.

### Terminal and multiplexer (tmux) compatibility

When running inside terminal multiplexers (`tmux`, GNU Screen) or remote SSH
sessions:
- **Multiline input:** `Shift+Enter` inserts newlines in terminals supporting
  extended keys. In default `tmux` or terminal setups that do not differentiate
  `Shift+Enter` from `Enter`, use `Ctrl+J` to insert newlines without
  submitting.
- **Output navigation:** In inline mode (`tui.fullscreen: false`) finished
  output is written once to the terminal's native scrollback above the live
  frame, so terminal and multiplexer copy mode (`tmux` `prefix+[`, herdr
  `prefix+e`), wheel scrolling, and the outer terminal's own pager all reach
  the full transcript. Inside the app, `PgUp`/`PgDn` scroll the live viewport;
  in viewport selection mode (entered via mouse click or drag), single keys
  `g`/`G` scroll to top/bottom, `j`/`k` scroll line-by-line, `d`/`u` (or
  `Ctrl+D`/`Ctrl+U`) scroll half-page down/up, and `Home`/`End` jump to
  top/bottom. A click-drag selection copies every output entry the drag
  touches.
- **Fullscreen mode has no scrollback:** `tui.fullscreen: true` (the default)
  runs on the terminal's alternate screen, which by design keeps no history.
  Only the live frame is visible and `PgUp`/`PgDn` scroll it in-app; the
  terminal's copy mode and wheel see nothing. Use `/tui` or `/set
  tui.fullscreen false` to switch to inline mode at runtime — no restart
  needed — when you need the transcript in the scrollback.
- **OSC-52 clipboard:** Headless clipboard copying emits OSC-52 escape
  sequences. Under `tmux` (≥ 3.2), sequences are automatically wrapped with
  DCS passthrough envelopes (`\033Ptmux;\033...`) to reach the host terminal.
  Note that tmux requires `set -g allow-passthrough on` in `~/.tmux.conf` for
  DCS passthrough.
- **Mouse tracking:** Disabled by default (`tui.mouse: false`). Set `tui.mouse:
  true` in config to enable mouse wheel scrolling and click-drag text
  selection inside the TUI viewport. When enabled, terminal mouse events are
  captured by the TUI, which bypasses native terminal / tmux copy-mode
  selection unless holding `Shift` (supported by many terminal emulators,
  e.g. Windows Terminal, iTerm2, kitty, xterm, and tmux mouse mode). With
  mouse tracking off the terminal/multiplexer owns the wheel, which scrolls
  the native scrollback in inline mode and does nothing useful in fullscreen
  mode.

### Herdr integration

When shmorby runs in a Herdr pane, it automatically reports `idle`,
`working`, and `blocked` state, registers a restore command for persisted
sessions, and releases the pane on exit. No configuration is needed;
the integration is inactive outside Herdr. Session restore commands
require Herdr 0.9.2 or newer and `shmorby` must be available on `PATH`.
Without those restore requirements, state reporting and release still work.

To verify the integration in a Herdr pane, run
`herdr pane get "$HERDR_PANE_ID"` and `herdr agent list`. A named Herdr
session can be stopped and restarted to check that the persisted shmorby
session is restored.

### Web search and fetch configuration

Both tools are **disabled by default** and available in all agent
modes when enabled.

#### websearch

```yaml
tools:
  websearch:
    enabled: true
    engine: searxng          # "searxng" (local) or "exa" (cloud)
    base_url: http://localhost:8888  # SearXNG instance URL (required for searxng)
    exa_api_key: ""          # Required for exa engine
```

| Field | Default | Description |
|-------|---------|-------------|
| `enabled` | `false` | Enable the websearch tool |
| `engine` | `searxng` | Search backend: `searxng` (local, no CAPTCHAs) or `exa` (cloud API) |
| `base_url` | — | SearXNG instance URL (required when engine is `searxng`) |
| `exa_api_key` | — | Exa API key (required when engine is `exa`) |

**SearXNG setup**: Your SearXNG instance must have **JSON output format enabled**. In `settings.yml`:

```yaml
search:
  formats:
    - html
    - json    # Required for shmorby
```

Default SearXNG URL: `http://localhost:8888` (typical Docker/port config).

#### webfetch

```yaml
tools:
  webfetch:
    enabled: true
```

| Field | Default | Description |
|-------|---------|-------------|
| `enabled` | `false` | Enable the webfetch tool |

**Behavior**:
- Fetches any HTTP/HTTPS URL and returns plain text
- **SSRF protection**: blocks private/loopback IPs (127.0.0.1, 10.x, 192.168.x, etc.)
- Default max: 64 KiB; absolute max: 1 MiB
- Configurable timeout per request (default 120s, set via `tools.timeout`)
- Strips null bytes from response

## Slash commands

| Command | Description |
|---------|-------------|
| `/help` | Show help overlay with keybindings, commands, modes |
| `/set [options] <path> <value>` | Set a config value; persist by default |
| `/unset [options] <path>` | Remove a config override |
| `/config path` | Show the selected config file |
| `/quit` | Exit shmorby |
| `/reset` | Clear conversation history |
| `/model` | Show or select the model |
| `/model <name>` | Switch LLM model directly |
| `/platform` | Open the platform/model selector on Platform |
| `/platform <name>` | Switch LLM provider directly |
| `/apikey` | Set API key for current provider (masked in REPL) |
| `/agent <mode>` | Switch agent mode (operate, diagnose, chat, code) |
| `/scope` | Show loaded scope context and size |
| `/memory` | Memory management (search, forget, clear, stats) |
| `/context` | Token usage, compression, and model info |
| `/executions [all\|status]` | List durable executions from the session DB |
| `/cancel <id>` | Cancel a running execution by ID |
| `/log <level>` | Set log verbosity (debug, info, warn, error) |
| `/tui` | Toggle fullscreen mode (TUI) |

In the TUI, `Ctrl+O`, `/model`, and `/platform` open one
keyboard-driven selector. Filter the active pane by typing, use Tab to move
between Platform, Model, and available Reasoning choices, and press Enter to
apply the selection. Model catalogs load asynchronously; direct
`/model <name>` and `/platform <name>` commands remain available.

`/executions` and `/tui` are TUI-only. `/apikey` differs by
frontend: the REPL ignores inline keys and uses a masked prompt, while the
TUI takes `/apikey <key>` inline, so the key is visible on screen and in
scrollback.

In the TUI, `Ctrl+Z` safely suspends shmorby and restores the terminal to the
shell. Run `fg` to resume it.

## Agent modes

### Operate (default)

Full shell, SSH, sudo, and AWS tool access. Also includes the `find`
tool (glob-based file search, confined to the project root), the `task`
tool (parallel subagent dispatch), any MCP server tools when configured,
the file and search tools (`file_read`, `file_edit`, `file_write`,
`grep`) gated by their permissions and confined to the project root,
`ledger_get`/`ledger_set` when the ledger is enabled, and
`websearch`/`webfetch` when enabled. Follows the observe → plan →
execute → verify cycle.

### Diagnose

Read-only inspection. The tool set is `shell`, `ssh`, `sudo`, `aws`,
`ledger_get` (when the ledger is enabled), plus `websearch` and
`webfetch` when enabled. Shell, `sudo`, and `ssh` commands are
restricted by a mutating-command guard that blocks `rm`, `mv`, `dd`,
`mkfs`, package install/remove, systemctl start/stop, redirects to
`/etc`, `chmod`/`chown` on sensitive paths, `eval`, command
substitution and `curl`/`wget` piped to a shell.

### Chat

General conversation and research. Advertises `websearch` and `webfetch`
tools — no infrastructure tooling. Both tools are disabled by default;
enable them in `tools.websearch.enabled` and `tools.webfetch.enabled` in
config. See `examples/shmorby.yaml` for configuration.

### Code

Coding agent mode for reading, editing, writing, and reasoning about
codebases. Advertises `file_read`, `file_edit`, `file_write`, `find`,
`grep`, `shell`, and `task` tools, plus `websearch`/`webfetch` when
enabled. Useful for software development tasks like code review,
refactoring, bug fixes, and feature implementation. The agent follows
a read-before-write workflow and produces minimal diffs. Code mode is
a restricted profile: it does not advertise `ssh`, `sudo`, `aws`,
ledger, or MCP tools.

**Project root anchoring** (like opencode): the directory shmorby is
launched from becomes the project root. File and search tools are confined
to the root — paths that resolve outside it are rejected, and symlinks are
evaluated so `../` + symlink escapes cannot bypass the boundary. To
operate on a specific path outside the root, add a glob to
`code.allowed_patterns`. Blocked patterns (`.git/`, `vendor/`,
`node_modules/`, `.idea/`, `.vscode/`) are always rejected. Override the
default root with `code.workdir` in config. See the `code` config section
in `examples/shmorby.yaml`.

Switch with `Tab`/`Shift+Tab` (empty input), `/agent diagnose`, `/agent chat`,
`/agent code`, and `/agent operate` in the TUI, or set `agent.default` in config.

## Examples

```text
❯ deploy nginx reverse proxy for app on :8080
✓ Installed nginx
✓ Created /etc/nginx/sites-available/app
✓ Enabled site and reloaded nginx
✓ curl http://localhost:8080 → 200 OK
```

```text
❯ check disk usage on all production hosts
$ df -h | awk '$5 > 80%'
server1: /dev/sda1  92%  (14G available)
server3: /dev/sdb1  85%  (28G available)
```

```text
❯ why is the api pod in crashloop
$ kubectl describe pod api-7f8b9c --tail=20
$ kubectl logs api-7f8b9c --previous
Exit code 1: database connection refused at /app/db.go:42
```

```text
❯ /agent chat
Switched to chat mode.
❯ what's the latest on the ozone layer?
[websearch: "ozone layer 2026 news"]
According to NOAA, the 2026 Antarctic ozone hole...
```

## Permission system

Permissions gate shell, SSH, sudo, AWS, subagent, MCP, web, ledger,
and file tools:

| Permission | Default | Effect |
|------------|---------|--------|
| `shell` | ask | Requires approval |
| `ssh` | ask | Requires approval |
| `sudo` | ask | Requires approval; disabled by default |
| `aws` | ask | Requires approval; disabled by default |
| `task` | ask | Gates subagent dispatch (operate mode) |
| `mcp` | ask | Gates MCP tools (when `mcp.servers` set) |
| `websearch` | ask | Follows `shell` perm; disabled by default |
| `webfetch` | ask | Follows `shell` perm; disabled by default |
| `ledger_get` | ask | Follows `shell` perm (read-only) |
| `ledger_set` | ask | Follows `shell` perm (mutating) |
| `find` | allow | Gates glob file search tool |
| `file_read` | allow | Gates file-read tool (read-only) |
| `file_edit` | ask | Gates file-edit tool |
| `file_write` | ask | Gates file-write tool |
| `grep` | allow | Gates grep tool |

Set in the `permission` section of config. Options: `allow`, `ask`, `deny`.

### Interactive prompts

Tools with `ask` level show an inline y/n/a prompt:

- **y** — allow this tool call
- **n** — deny this tool call
- **a** — allow subsequent calls for this tool in the current turn

Prompts appear in the TUI (inline) or REPL (stdin). Interactive decisions
are persisted with their execution link; timeout and restart recovery deny
rather than allow. The audit trail records who made each decision, its
source, and any scope grant.

`permission.interactive` is still accepted in config and via `/set`, but
it is not currently consulted when deciding whether to prompt: `ask`
tools prompt in both frontends regardless of its value.

### Permission presets

Built-in command-level presets (see `internal/tools/presets.go`):

| Preset | Purpose |
|--------|---------|
| `destructive` | Blocks `rm -rf`, `mkfs`, `dd`, `shred` |
| `service` | Gates `systemctl stop/restart/disable` |
| `package` | Allows install, gates remove |
| `network` | Gates `iptables`, `ufw`, `netplan` |
| `user` | Gates user/group add/mod, blocks deletion |
| `ssh` | Allows `ssh`, `scp`, `rsync` |
| `aws` | Allows describe/ls, gates S3 delete, blocks instance termination |
| `sudo` | Gates `sudo` service/user commands, blocks user deletion |

`permission.presets` lists built-in preset names; unknown names are
ignored. Custom rules (`permission.rules`) take precedence over presets.

### Custom rules

```yaml
permission:
  rules:
    - match: "rm -rf /"
      action: deny
      reason: "destruction of root filesystem"
    - match: "aws ec2 terminate-instances *"
      action: deny
      reason: "instance termination"
```

Rules use glob matching. The first matching rule wins. Tool-level `deny`
always wins regardless of rules.

### Sudo authentication

The `sudo` tool is disabled by default. When enabled, authentication
is configured by `tools.sudo.auth`:

```yaml
tools:
  sudo:
    enabled: true
    auth: prompt          # passwordless | prompt | file | askpass
    password_file: ""     # auth: file; regular 0600 file owned by you
    askpass: ""           # auth: askpass; absolute helper path
```

| Mode | Credential path |
|------|-----------------|
| `passwordless` (default) | `sudo -n` only; requires NOPASSWD. |
| `prompt` | Masked TUI/REPL prompt, out-of-band from the model. |
| `file` | Regular 0600 file owned by you, at most 4 KiB. |
| `askpass` | `SUDO_ASKPASS` helper; password never enters Shmorby. |

The tool probes `sudo -n true` first. A valid sudo timestamp avoids any
credential access. Otherwise it validates once with `sudo -v`, probes
again under `LC_ALL=C`, then runs the command with `sudo -n` and the
caller's locale unchanged. A single `sudo -S`/`sudo -A` fallback covers
an expiry race. There are no
password retries: three consecutive rejections trigger a 60-second
backoff.

Passwords are never accepted as tool arguments and never returned to
the model. Prompt responses are not logged, audited, persisted in
sessions or memory, or placed in argv or the environment. `auth: file`
rejects symlinks, wrong owners, group/other permissions, NUL bytes, and
oversized files. `auth: askpass` requires an absolute, executable
helper that is not writable by group or other; the helper is trusted
code running as you. On Windows only `passwordless` is accepted.

On a headless or piped REPL, `auth: prompt` fails closed. Use `file` or
`askpass` for automation.

### Blast radius

- **sudo** — authentication is configured by `tools.sudo.auth`
  (`passwordless` by default). NOPASSWD is no longer required; use
  `prompt`, `file`, or `askpass` for password-based sudo. On Windows
  `sudo` is disabled by default (`tools.sudo` `enabled: false`) and
  password modes are rejected; use `gsudo` manually if needed.
- **ssh** — uses `BatchMode=yes` and `StrictHostKeyChecking=accept-new`.
  Requires SSH key-based auth. OpenSSH ships on Windows 10 1809+;
  smoke-tested via `install.ps1`.
- **aws** — uses the AWS CLI. Credentials from env/credentials file.

## Known limitations

Shmorby is a single-user, single-process local tool. See
[SAFETY.md](SAFETY.md) for the full guarantees and failure behavior.

- There is no daemon, HTTP API, multi-user support, or remote approval.
  The backend event stream is in-process and is lost on restart.
- A crash or `SIGKILL` can leave child process groups running. Startup
  reconciliation marks them `orphaned` or `unknown`; use
  `shmorby session executions --reconcile --kill` to terminate verified
  orphans.
- Best-effort audit is the default and can drop buffered records. The
  local hash chain detects casual tampering but is unkeyed and has no
  external anchor; it is not compliance-grade.
- Redaction is best-effort. Terminal output, session titles, memory
  commands/args, images, config files, and prompts sent to the provider
  are not covered. Only the ledger is encrypted at rest.
- Concurrent writers to one session are last-writer-wins; there is no
  cross-process session lock. Session cleanup is manual.

## Building on Windows

```powershell
# Native build (requires mingw for CGO + go-sqlite3)
choco install mingw        # or: scoop install mingw
go env -w CGO_ENABLED=1
go build -o shmorby.exe ./cmd/shmorby
.\shmorby.exe --validate
.\shmorby.exe --validate --config examples\shmorby.windows.yaml

# Via Makefile
make build-windows          # amd64
make build-windows-arm64    # arm64
```

Planned release artifact (when workflow added):
`shmorby-windows-amd64.zip` (contains `shmorby.exe` +
`examples\shmorby.windows.yaml`). Code signing is
optional. Cross-compile from Linux requires `zig cc`
or `mingw`; native Windows build is the v1 recommendation.

Use `--no-tui` as primary on Windows if `getTermSize`
fails; TUI (bubbletea) works in Windows Terminal but
falls back to REPL automatically.

On Windows the shell dispatch in `internal/tools/shell.go`
uses `powershell -NoProfile -NonInteractive -Command`,
`cmd /d /c`, or `bash -c` derived from
`agent.shell`. Empty `agent.shell` prefers `pwsh` over
`powershell` when in `PATH`, else `%ComSpec%`.

## License

Shmorby is free software under the [GNU General Public License,
version 3 or later](LICENSE) (`GPL-3.0-or-later`). There is no
warranty; see [LICENSE](LICENSE) sections 15-17 and the summary in
[NOTICE.md](NOTICE.md).

The Go modules linked into the binary are licensed separately under
MIT, BSD-3-Clause, Apache-2.0, and MPL-2.0. Copyright notices and full
license texts are in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
