# How Shmorby Works — Architecture & Workflow
---

For durability, approval, audit, and redaction guarantees, see
[SAFETY.md](SAFETY.md).

## 1. What Is Shmorby?

Shmorby is an **AI sysadmin agent** — primarily for operations, with an
opt-in `code` mode for file-level codebase work. It operates infrastructure
via shell, SSH, sudo, and AWS CLI commands. Provider-agnostic: swap
between Ollama (local/free), OpenAI, OpenRouter, or OpenCode Zen with a
config change.

**Key distinction** from coding agents (OpenCode, Claude Code, Cursor):
- Shell-first prompt and workflow; operate advertises the full
  registered tool set, including file tools, but does not steer the
  model toward file editing
- Operational scope (hosts, services, environments), not a git worktree
- Artifacts are scripts and config files, not application code
- Workflow reads as a sysadmin runbook, not an IDE session

**Code mode** (`/agent code`): opt-in coding profile that narrows the
advertised tools to `file_read`, `file_edit`, `file_write`, `find`,
`grep`, `shell`, `task`, and web tools, and uses the coding prompt.
File tools are also registered in operate mode (gated by their
permissions); code mode's difference is the restricted profile and
coding workflow.

---

## 2. Layered Architecture

```
  TUI (bubbletea)  ────  stdin REPL (--no-tui)
        │                  │
        └──────────┬───────┘
                   ▼
          backend.Backend contract
                   │
          app.InProcess implementation
                   │
          Agent loop + session ◀────▶ LLM provider registry
                   │                         │
                   │                   ┌─────┴─────┐
                   │                   │           │
                   │                 OpenAI    OpenRouter
                   │                 Ollama    OpenCode Zen
                   │
                   ├── agent mode (operate | diagnose | chat | code)
                   ├── scope context (SCOPE.md + instructions)
                   ├── memory (vector similarity + SQLite metadata)
                   ├── context compressor (token estimation + offload)
                   └── permissions (granular rules + presets)
                   │
                   ▼
          Tool runner (shell | ssh | sudo | aws | find | task |
                       websearch | webfetch | file_read | file_edit |
                       file_write | grep | ledger_get | ledger_set |
                       mcp*)
```

### Package map

| Package | Role |
|---------|------|
| `cmd/shmorby` | CLI entrypoint (Cobra) |
| `internal/config` | Layered YAML merge |
| `internal/xdg` | Cross-platform path resolution |
| `internal/llm` | Provider interface + backends |
| `internal/agent` | Agent loop, modes, prompts, `/set` overrides, stdout fmt |
| `internal/backend` | Frontend interface and stable event envelope |
| `internal/app` | Shared in-process backend implementation |
| `internal/herdr` | Optional Herdr pane state and session reporter |
| `internal/tools` | Registry, schemas, permissions, find/task, file tools, MCP |
| `internal/exec` | Unified Executor interface + OSExecutor (process-group isolation, context-aware pipe reads) |
| `internal/session` | Message history + SQLite persistence/resume |
| `internal/execution` | Durable execution rows, output paging, cancellation |
| `internal/approval` | Persisted approval requests, decisions, expiry |
| `internal/scope` | Load SCOPE.md + instructions |
| `internal/tui` | Bubbletea model, views, theme, overlays, render cache |
| `internal/memory` | SQLite + chromem-go vector store |
| `internal/context` | Token estimation, compression, offload |
| `internal/audit` | SQLite audit store: runs, outputs, perms, subagents |
| `internal/redact` | Secret-pattern redaction for persisted output/args |
| `internal/secret` | Out-of-band credential prompt + source validation |
| `internal/ledger` | Encrypted environment ledger (age + flock / LockFileEx) |
| `internal/health` | Self-diagnostics (`shmorby doctor`) + `Degraded` wrapper |
| `internal/util` | Path expansion, size-limited reads, UUID generation |

### Backend event contract

The TUI and REPL submit turns through the same in-process backend. The
TUI keeps its existing non-streaming turn behavior; the interactive REPL
opts into progressive text events. Subscriptions use a stable JSON
envelope; each emission has its own UUID and UTC timestamp. `data`
contains the event-specific JSON payload.

```json
{
  "id": "event-id",
  "type": "execution.started",
  "created": "2026-02-14T12:00:00Z",
  "session_id": "session-id",
  "input_id": "input-id",
  "execution_id": "execution-id",
  "approval_id": "",
  "data": {}
}
```

Defined types cover session, input, execution, approval, message, text and
reasoning streams, tool, context-compaction, usage, and config lifecycle
events. `input.failed` marks a turn that ended with an ordinary error;
`input.cancelled` marks a turn whose context ended, including cancellation
or deadline. Both are terminal input events. This channel is in-process
only; it is not an HTTP or SSE API.

---

## 3. The Agent Loop

The core loop (one "turn" per user message):

1. **Append user message** to session history
2. **Estimate tokens** — if over model's context threshold, compress
   or offload
3. **Inject context** — scope docs, memory entries, agent prompt
4. **LLM call** — with tools filtered by agent mode + permissions
5. **Execute tool calls** — selected tools (shell, ssh, sudo, aws,
   find, task, file/search tools, ledger, websearch, webfetch; up to
   20 iterations)
6. **Append results**, goto step 2 if more tool calls
7. **Text-only reply** — print; await next input
8. **Tool error** — return structured error to model; don't crash
9. **Step cap** — inject summary instruction, force final reply

---

## 4. Agent Modes

| Mode | Tools | Use case |
|------|-------|----------|
| **operate** | all registered tools; shell-first prompt | Infra mgmt |
| **diagnose** | shell/ssh/sudo/aws, ledger_get, web* (read-only) | Inspection |
| **chat** | websearch*, webfetch* | Conversation |
| **code** | file/search tools, shell, task, web* (no infra) | Codebase work |

*Gated by config and permissions; operate exposes every registered
tool (including file and ledger tools); code mode filters out ssh,
sudo, aws, ledger, and MCP tools. sudo/aws/websearch/webfetch are
disabled by default; mcp tools exist only when `mcp.servers` is
configured; file tools are gated by their individual permissions.

Switch via `/agent operate`, `/agent diagnose`, `/agent chat`,
`/agent code`, or Tab/Shift+Tab in TUI.

**Read-only guard** (shell, sudo, and ssh in diagnose mode): blocks `rm`,
`mv`, `dd`, `mkfs`, package install/remove, systemctl start/stop,
redirects to `/etc`, `chmod`/`chown` on sensitive paths, `eval`,
`$()`/backtick command substitution containing mutating verbs, `xargs`
piped to mutating verbs, `tee` to sensitive paths, and `curl`/`wget`
piped to a shell. The guard applies to `shell`, `sudo`, and `ssh`
tool invocations. It is a regex over the command text, so it does not
inspect `aws` verbs or interpreter one-liners, and it cannot verify
what an allowed command actually does; [SAFETY.md](SAFETY.md) lists the
known gaps.

**Project root anchoring (file tools)**: the directory shmorby is
launched from becomes the project root for file and search tools. They
are confined to the root: paths resolving outside it are rejected unless
matched by `code.allowed_patterns`, and symlinks are evaluated so `../`
+ symlink escapes cannot bypass the boundary. Blocked patterns (`.git/`,
`vendor/`, `node_modules/`, `.idea/`, `.vscode/`) are always rejected —
also without a project root, where the blocked-name check itself
resolves symlinks before deciding. New files and directories written by
`file_write` are created through the process umask (no hardcoded
world-readable mode); existing files keep their permissions.
`file_read` also refuses non-regular files (device nodes, FIFOs,
directories) and files above a 10 MiB cap to prevent OOM; `file_edit`
reads through a single handle and replaces via an atomic rename to
prevent TOCTOU corruption and symlink write-through. Override the root
with `code.workdir` in config.

**Runtime config overrides**: the `/set` command modifies config at runtime
and propagates changes to affected components (provider, model, memory
auto-capture, tool timeouts, logging level, TUI theme, individual
permission levels, context compression mode). Changes are applied
immediately and reflected in the `/help` parameter listing.

---

## 5. Sysadmin Workflow (prompt guidance)

The model is prompted to follow this runbook pattern:

1. **Discover** — `systemctl`, `ss`, `df`, package managers, cloud
   describe/list
2. **Plan** — state intent; list steps; call out blast radius
3. **Execute** — one logical step per tool call
4. **Verify** — health checks, logs, ports, `curl`, AWS describe
5. **Document** — append notes to a runbook file if asked

---

## 6. Permission System

Three layers, evaluated in order:

| Layer | Example |
|-------|---------|
| Tool-level | `shell: allow`, `sudo: ask`, `task: ask`, `mcp: ask` |
| Command rules (glob) | `match: "rm -rf /" ⇒ deny` |
| Built-in presets | `destructive`, `service`, `package`, `network`, `user`, `ssh`, `aws`, `sudo` |

**Interactive prompts**: tools with `ask` level show inline `y/n/a` in
TUI or REPL. Requests are stored in `sessions.db` before the prompt is
delivered and link to the pending execution. Decisions are persisted
before execution continues. `a` records an `always` decision scoped to
the current turn; each covered call still gets an audit entry. Requests
time out after five minutes and deny. Pending requests are expired and
denied during startup recovery.

### Sudo authentication

`tools.sudo.auth` selects `passwordless` (default), `prompt`, `file`,
or `askpass`. Approval is always evaluated first: a denied or timed-out
approval never reaches the credential prompt. Password entry is
authentication, not authorization.

The sudo tool probes `sudo -n true`. If sudo reports that a password is
required, the configured source supplies one credential, which is
validated with `sudo -S -v` (or `sudo -A -v`) and then discarded. A
second `sudo -n true` probe checks timestamp reuse under `LC_ALL=C`;
the real command then uses `sudo -n` with the caller's locale
unchanged. A single direct `-S`/`-A` fallback covers an expiry race.

Prompt mode uses a masked TUI widget or REPL reader. The request
carries only the tool, redacted command, and a fixed prompt; the
response is never placed in model context, audit, sessions, memory,
logs, argv, or the environment. Headless and piped REPLs fail closed;
use `file` or `askpass` instead. File mode requires a regular 0600 file
owned by the user. Askpass mode sets `SUDO_ASKPASS` only for the child
and is the only mode where the password never enters Shmorby.

Three consecutive rejected passwords trigger a 60-second backoff. The
counter is in memory only.

**Audit trail**: every permission decision, execution lifecycle event,
and subagent dispatch is written to a SQLite database at
`$XDG_DATA_HOME/shmorby/audit.db` (default
`~/.local/share/shmorby/audit.db` on Unix,
`%LOCALAPPDATA%\shmorby\audit.db` on Windows).

Tool-run records (tool, args, exit code, duration, captured
stdout/stderr capped by `audit.output_capture_max_bytes`, default
64 KiB) are written by the command and network tools only: `shell`,
`ssh`, `sudo`, `aws`, `ledger_get`, `ledger_set`, `websearch`, and
`webfetch`. `file_read`, `file_write`, `file_edit`, `grep`, `find`,
`task`, and MCP-adapted tools write no tool-run record; their calls
still produce permission and execution records, so the audit database
cannot be used to reconstruct file access. Permission records also
carry the matched rule, decision, reason, approver, decision source,
and scope. Secrets (AWS keys, Bearer
tokens, API keys, private keys, Slack/Stripe/npm/GitLab tokens, JWTs,
DB connection strings, etc.) are redacted from output and args
before storage via `internal/redact`. Query it with the `audit` CLI
subcommand: `audit list`, `audit get <id>`, `audit session <id>`,
`audit export --format json|csv`, `audit vacuum`, `audit stats`.
Retention is manual through `audit vacuum` (default cutoff 365 days).

---

## 7. Memory System

Two layers:

| Layer | Backend | Purpose |
|-------|---------|---------|
| Session | In-memory list (max 1000 messages) | Current REPL session |
| Persistent | SQLite + chromem-go vectors | Cross-session retrieval |

**Episodic memory**: every tool execution is optionally persisted with
command, result, exit code, tags. Embedding via Ollama or OpenAI.
Persisted results are run through `internal/redact` so credentials in
tool output never land in the memory store.

**Memory-aware loop**: before each LLM call, retrieve top-K relevant
entries and inject as context. Reduces calls for repeated tasks.
Injected entries are wrapped in header/footer text marking them as
untrusted reference data, since tool output can be attacker-influenced
and must never be read as instructions.

**Token budget**: `memory.context_budget` (default 0 = unlimited) caps
the injected memory context to a token estimate, dropping the
lowest-ranked entries to fit. Extractive outcome summaries (exit code +
result head) are stored per entry so retrieval matches on results, not
just commands.

**Commands**: `/memory`, `/memory search <query>`,
`/memory forget <id>`, `/memory clear`, `/memory stats`.

---

## 7b. Session Persistence

Conversations are persisted continuously to SQLite
(`internal/session/store.go`, `sessions.db` under the xdg data dir)
so they survive exits and crashes and can be resumed. Same storage
idioms as audit/memory: `mattn/go-sqlite3`, WAL, `PRAGMA
user_version` migration ladder (newer DBs refuse to open), 0600 file
mode.

Five tables: `sessions` (metadata: title, directory, agent mode,
provider, model, parent link, timestamps, `last_seq`),
`session_messages` (PK `(session_id, seq)`, role, content, tool
correlation fields, JSON tool calls, images, `input_id`),
`executions` (durable tool execution rows), `execution_output`
(paginated output chunks), and `approvals` (durable requests and
decisions). Schema v3 adds the `input_id` column with a per-session
unique index plus the executions table. Schema v4 adds owner and
process identity tokens so reconciliation can distinguish live
sibling instances and recycled PIDs. Schema v5 adds execution
correlation fields (`message_id`, `args_redacted`, `approval_id`),
`output_ref`, and the `execution_output` table. Schema v6 adds the
`approvals` table.

**Write path.** `Session.BindStore()` turns every append into a
write-through inside the session mutex: the agent loop flushes each
completed turn via `AppendMessages`, so persistence granularity
matches the turn granularity the model sees. A session row is
created lazily on the first *user* message (no empty-session
clutter) with the title derived from that message (~60 chars). Every
write also touches `updated_at`, keeping "most recent" ordering
cheap via the `(directory, updated_at)` index. `SetMessages` (the
compressor rewrite) re-persists the whole window transactionally, so
the DB mirrors exactly what the model sees — compressed stubs
included. The `MaxSessionMessages` trim triggers the same resync.

**Save on exit.** `Session.Sync()` is called from a defer in `main`
before the store is closed. It flushes the session's in-memory
metadata to the SQLite row, ensuring that runtime config changes
(`/model`, `/agent`, `/platform`) that did not trigger a turn are
still persisted on exit. The defer ordering guarantees the flush
runs before `Store.Close()`, so the WAL checkpoint captures it. A
`sessionMetaUpdater` callback on the `ConfigOverrider` keeps the
session's metadata in sync with the live config after each runtime
override.

**Redaction.** All persisted content, tool-call args and tool
output run through `internal/redact` at store-write time
(`SecretString` for text, JSON-tree redaction for tool args so the
payload stays parseable). The live in-memory window keeps the raw
text; only disk copies are scrubbed — same policy as audit/memory.

**Images.** Clipboard images attached to a user turn are persisted
up front: `persistUserImages` content-addresses the bytes under
`images/<session-id>/<sha256><ext>` in the xdg data dir (`0600`
files inside `0700` dirs) and stores only an `ImageRef`
(`media_type` + data-dir-relative path) JSON array in the
`session_messages.images` column (schema v2 adds it), so multi-MiB
base64 never bloats the database. Caps are 20 MiB per image and
40 MiB per message; oversized, unrecognized, or unwritable images
are dropped with a warning instead of failing the turn. Refs are
re-resolved against the data dir on load, so a corrupted row cannot
read arbitrary files, and `LoadImages` skips missing or unreadable
files so content drift after a resume never hard-fails a request.
Unlike every other persisted payload, image pixels are never
redacted — the resume path re-attaches them verbatim.

**Resume.** `shmorby -c` resumes the most recent root session for
the launch directory, `-s <id>` a specific one. Sessions are scoped
to their stored working directory: a resume from another cwd chdirs
to it (and says so) *before* config re-load, scope, and project-root
resolution, then config is re-read with the session's stored
provider/model/agent mode applied as flag-level overrides (unless
CLI flags win). The session keeps its id, so `audit session <id>`
stays continuous across restarts. On load, a trailing incomplete
tool-call turn (crash/SIGINT between the assistant `tool_calls` row
and its results) is truncated from both memory and store, so a
restored history is always a valid provider payload.

**Retention.** `session prune` deletes archived/inactive sessions
older than `retention_days` and trims past `max_sessions`, skipping
anything written in the last 5 minutes (a live process touches its
row on every message). The sweep is manual in v1 (run it directly
or from cron); both passes resolve to a single all-or-nothing
delete transaction.

**Input idempotency.** TUI and REPL submissions carry a generated
`input_id`. The agent loop checks `Session.FindInput` before starting
a turn and returns the persisted assistant reply via
`FindInputReply` for a duplicate key. `appendLocked` drops a duplicate
user message and everything after it so a retry cannot append a
second assistant turn. The store enforces uniqueness per
`(session_id, input_id)`, and the audit entries carry the same key.

**Executions and cancellation.** `internal/execution` creates a row
before permission evaluation (`pending_approval`), starts it before
the tool runs (`running`), and records a terminal status on return.
The row carries redacted arguments, a canonical argument hash, the
tool-call ID, and the execution ID that audit entries and permission
decisions reference. On finish, tool output is redacted, split into
bounded chunks (32 KiB), capped at 1 MiB, and written to
`execution_output`; `Manager.Output` pages it by cursor. The TUI's
`/executions [all|status]` command reads these rows from the database,
so active executions remain visible beyond in-memory tool events.
Cancellation is execution-scoped: from the TUI or REPL, `/cancel <id>`
requests it, and `cancel_requested` becomes `cancelled` only after the
process group is confirmed gone, otherwise `kill_failed` with the PID.
Command tools report their process-group leader and exit code through
the execution context. Parent-death signals are intentionally not
used: Go delivers `Pdeathsig` when the creating thread exits, which
can kill a child while shmorby is still running. Orphaned groups are
reported by reconciliation instead.

**Startup reconciliation.** Before the TUI/REPL starts, and via
`shmorby session executions --reconcile`, stale `pending_approval`,
`running`, `cancel_requested`, and prior `orphaned` rows are checked.
A row is `orphaned` only when its recorded process start identity
still matches a live process group; otherwise it becomes `unknown`.
Rows owned by a live shmorby instance are left alone, and `--kill`
refuses to signal a PID whose identity changed. Rows are never marked
succeeded.

**Scope notes (v1).** Two processes resuming the same session are
last-writer-wins per `(session_id, seq)`. Subagent child sessions
stay in-memory; TUI pickers (`/sessions`), `--fork`, export, and
`/reset`→archive+rotate are planned M2/M3 follow-ups.

---

## 8. Context Compression

Evaluated before every LLM call:

1. Get model's `ContextWindow` (API-fetched at startup; OpenAI falls
   back to a builtin registry of known context windows)
2. Estimate token count (tiktoken, model-resolved); text is always
   tokenizer-based, and attached images add a conservative tile cost
   (`llm.EstimateImageTokens`: 85 base + 170 per 512-px tile, 2200
   flat when the header can't be decoded)
3. If over `ContextWindow × threshold` (default 80%): compress

**Two-phase compression**:
- Phase 1: Summarize large tool outputs (keep exit code, first/last N
  lines, errors)
- Phase 2: Collapse old message pairs into `[compressed]` summaries
  using an extractive default summarizer that preserves important tail
  content (exit codes, error messages, status markers). When
  `context.summary_model` and/or `context.summary_provider` are set,
  the older half is summarized by the configured LLM instead (empty
  field = use the main provider/model; credentials come from the same
  sections as the main provider). LLM failures and empty results fall
  back to extractive; summary input is capped (head/tail 50k chars)
  and output is bounded by the model's max output tokens.

**Offloading**: before summarization, full messages are saved to SQLite
memory for RAG retrieval. Offloaded messages use a sliding-window summary
(head 250 + tail 250 chars) instead of head-only truncation.

**Memory dedup**: memory context is deduplicated against session content
before injection to avoid overlap with `[compressed]` entries.

**Prompt caching**: messages are ordered with stable prefix first (system
prompt + memory context + tool schemas) for OpenAI automatic prompt
caching. The prefix is byte-identical across all iterations within a turn.

**Modes**: `auto`, `aggressive` (60%), `conservative` (90%), `off`.
`auto` adapts to model size.

**Emergency pass**: when the outgoing request is estimated above 90%
of the context window, one compression pass runs with the mode forced
to `aggressive` for that call only; the configured mode is never
mutated.

**Thread safety**: the same compressor is shared by the main thread
and parallel subagents (`task` tool), so config writes (`/set
context.*`), cached estimates, and counters are mutex- or
atomic-guarded.

**Visibility**: status bar shows `ctx: 42k/128k (compressed 3x)`.

---

## 9. LLM Providers

Single `Provider` interface, 4 backends:

| Provider | Auth | Streaming | Embeddings |
|----------|------|-----------|------------|
| Ollama | None (local) | JSON-lines | `nomic-embed-text` |
| OpenAI | `openai.api_key` in YAML | SSE | `text-embedding-3-small` |
| OpenRouter | `openrouter.api_key` in YAML | SSE | — |
| OpenCode Zen | `opencode_zen.api_key` in YAML | SSE | — |

Ollama embeddings support Matryoshka `dimensions` (64–768) via
`memory.embedding.dimensions`; unset uses the model-native dimension.

**OpenRouter transport (`openrouter.api`).** OpenRouter exposes Chat
Completions at `/api/v1/chat/completions` and Responses at
`/api/v1/responses`. `auto` (default) keeps Chat Completions because
text models advertise both transports; `chat` and `responses` force a
transport. Full `vendor/model` IDs and OpenRouter routing are
preserved. Responses is stateless: requests always set `store: false`
and never send `previous_response_id`. Both transports support
streaming; per-model `models.<id>.reasoning_effort` applies to
Responses and `models.<id>.api` overrides `openrouter.api`. Invalid
transport and per-model effort values are rejected at provider
construction.

**OpenCode Zen transport (`opencode_zen.api`).** Zen and Go expose both
Chat Completions and Responses. `auto` (default) selects Responses for
models that require it (GPT-6 Astra/Cyber, GPT-6.1/6.2) and Chat
Completions otherwise; `chat` and `responses` force a transport. The
`opencode/` prefix routes to `/zen/v1/...` and `opencode-go/` routes to
`/zen/go/v1/...`, stripping the prefix from the model ID. Go inference
requests require `X-Opencode-Session` and fail before HTTP when it is
missing. Responses requests always set `store: false`, honor
`models.<id>.reasoning_effort` as `reasoning.effort` (the global
`openai.reasoning_effort` does not apply), and stream through the same
Responses SSE event mapper as OpenAI. Chat Completions streams through
the shared Chat SSE mapper. `models.<id>.api` overrides
`opencode_zen.api`. With `chat` forced, tool requests for
Responses-only models fail before HTTP, and model info reports tools
unsupported. Invalid per-model effort values are rejected at provider
construction.

**OpenAI tool transport (`openai.api`).** OpenAI has two request APIs.
`auto` (default) picks one per model; `chat` forces Chat Completions;
`responses` forces the Responses API. At provider construction, any
other `api` value, an invalid `openai.reasoning_effort`, or an invalid
`models.<id>.reasoning_effort` / `models.<id>.api` is rejected.
`models.<id>.api` overrides `openai.api` for that model.

| Model family | `auto` tool transport |
|---|---|
| GPT-5.4/5.5/5.6, GPT-6 Sol/Luna | Chat Completions, `effort: none` |
| GPT-6 Astra/Cyber, GPT-6.1/6.2 | Responses |
| Any other `gpt-6*` | Responses |
| All other models | Chat Completions, provider default |

Model matching strips a vendor prefix, lowercases, and requires a
`-`, `.`, or `_` boundary; the longest matching prefix wins. On Chat
Completions with tools, the first family sends
`reasoning_effort: "none"` when no override is set, because those
models cannot combine tools with reasoning effort. With `api: chat`, a
tool request for a Responses-only model fails before HTTP with an
actionable error, and the provider maps OpenAI's 400
`reasoning_effort` rejection to the same guidance.

Reasoning effort resolves per request: `models.<id>.reasoning_effort`
(exact request model, then bare name) wins over
`openai.reasoning_effort`; neither is set for most models by default.
The value is sent as `reasoning_effort` on Chat Completions and as
`reasoning.effort` on Responses.

**Azure OpenAI v1 (`openai.platform`).** `platform: azure` reuses the
OpenAI provider with Azure paths and auth. The base URL may be the
resource endpoint or include `/openai/v1`; it is normalized before
`/openai/v1/chat/completions` or `/openai/v1/responses` is appended.
Deployment names are sent unchanged as the model ID, so `model` must be
the deployment name. `auth: api_key` (default for Azure) sends the
`api-key` header; `auth: bearer` sends `Authorization: Bearer` with a
pre-issued Entra token from `openai.api_key` or `openai.api_key_env`.
Automatic Entra token acquisition and refresh is not implemented. The
v1 preset never sends a dated `api-version` query parameter; older API
versions and preview endpoints that require one are out of scope.
Azure's model endpoint does not report a context window, so set
`models.<deployment>.context_window` (and optionally
`max_output_tokens`) for deployment names that are not known OpenAI
model IDs.

Responses requests map the internal message list to `instructions`
plus `input` items (`function_call` / `function_call_output` for tool
turns, `input_image` data URLs for images), flatten tool definitions,
send `max_output_tokens`, and always set `store: false`. Streaming
maps `response.output_text.delta` to text,
`response.reasoning_summary_text.delta`/`response.reasoning_text.delta`
to reasoning, emits each function call once, then emits usage and
done. Non-streaming requests retry transient 429/500/502/503 responses
up to three attempts; a failed or incomplete response is an error
unless the only reason is `max_output_tokens` (reported as finish
reason `length`).

**Model info resolution** (cached, API-first):
1. Cache
2. Provider API call (live fetch)
3. OpenAI only: builtin registry of known context and max-output
   windows (`/v1/models/{model}` omits `context_length`); GPT-6 IDs
   fall back to this registry when the API query fails
4. Config override (`models.<name>.context_window`)
5. Fallback: `context.fallback_context_window` (default 128000)

Fallback guesses are cached but re-checked against config overrides on
every lookup, so a later `models.<name>.context_window` override still
applies.

Tool capability is transport-specific, so OpenAI recomputes
`SupportsTools`/`ToolCalling` on every `ModelInfo` call instead of
caching it; the shared cache stores provider-neutral metadata. The TUI
shows this in `/context model` (live fetch, 5s timeout) and warns on a
`/model` switch when the selected transport cannot call tools.

**Vision capability resolution** (`resolveVision` in
`internal/llm/modelinfo.go`):
1. Config override `models.<name>.supports_vision` (a bare model
   name also matches a vendor-prefixed runtime ID)
2. Provider-reported value (Ollama reads `capabilities` from
   `/api/show`)
3. Known-family heuristic on the name prefix (`gpt-4o*`, `gpt-4.1*`,
   `gpt-5*`, `gpt-6*`, `o3`, `o4-mini`, `claude-*`, `gemini-*`,
   `llava*`, `qwen2.5vl*`, `qwen3vl*`, `minicpm-v*`)
4. Unknown → false; attaching an image to a non-vision model fails
   before any request, pointing at `/model`

OpenCode Zen returns no capability metadata from `/v1/models`, so
vision there comes from an exact-ID map maintained next to the
context-window map (`mimo-v2.5`, `mimo-v2.5-free`,
`deepseek-v4-flash-vision-exp`; `mimo-v2.5-pro` is deliberately
false — prefix rules cannot distinguish it).

**Model selector**: providers optionally implement `ModelLister`
(openai, openrouter, ollama, opencode_zen). The TUI's `/model`,
`/platform`, and `Ctrl+O` open a shared Platform/Model picker. The Platform
pane exposes `opencode-go` as a route under the `opencode_zen` provider.
Catalog requests run asynchronously with a 5s timeout, filter the full
catalog, and display only the rows that fit the viewport. The current model
stays pinned when it is absent from the catalog. A conditional Reasoning
pane uses `llm.ReasoningOptions`; selection applies provider, model, and
per-model effort together through `ConfigOverrider.SetMany`. Go catalog rows
retain the `opencode-go/` prefix so selection preserves that route. Direct
`/model <id>` and `/platform <name>` remain available. Live values are
committed together. Persistence uses the existing per-key writer,
so a write failure can leave a partial YAML update while reporting
`applied; NOT saved`. `models["<id>"].reasoning_effort` is the only dynamic
`models.*` key applied live by `/set` or `/unset`; these commands require a
`ConfigOverrider` with a live provider reference. Other model overrides remain
restart-bound.

---

## 10. Configuration Layering

Later wins:

1. `/etc/shmorby/config.yaml` (Unix) or `%ProgramData%\shmorby\config.yaml`
   (Windows) — optional
2. `~/.config/shmorby/config.yaml` or `$XDG_CONFIG_HOME/shmorby/config.yaml`
   (Unix) or `%APPDATA%\shmorby\config.yaml` (Windows)
3. `--config` flag
4. `./shmorby.yaml` in cwd
5. CLI flags (`--provider`, `--model`, `--agent`)

Secrets via `api_key` fields in YAML.

Windows path registry (via `internal/xdg/dirs_windows.go`):

| Concept | Unix | Windows |
|---------|------|---------|
| User config | `~/.config/shmorby` | `%APPDATA%\shmorby` |
| System config | `/etc/shmorby` | `%ProgramData%\shmorby` |
| User data | `~/.local/share/shmorby` | `%LOCALAPPDATA%\shmorby` |
| RootPrefix | `/` | `VolumeName(Getwd())\` (e.g. `C:\`) |
| DefaultShell | `$SHELL` or `bash` | `pwsh` → `powershell` → `%ComSpec%` |

- **Workdir:** Unix `~/.local/share/shmorby/workdir`,
  Windows `%LOCALAPPDATA%\shmorby\workdir`
- **Log:** Unix `~/.local/share/shmorby/shmorby.log`,
  Windows `%LOCALAPPDATA%\shmorby\shmorby.log`
- **Audit/Memory DB:** Unix `~/.local/share/shmorby/*.db`,
  Windows `%LOCALAPPDATA%\shmorby\*.db`

---

## 11. Runtime Config Updates

The configuration key registry is shared by `/set`, `/unset`, `shmorby
config get/set/unset/path`, and `/help`. Every YAML path is accepted:
scalars and string lists use typed YAML values; maps and objects accept
inline YAML, for example:

```text
/set tools.timeout 90
/set scope.workdir /srv/infra
/set --yaml mcp.servers.db '{command: npx, args: ["-y", pkg]}'
/unset tui.theme
shmorby config get context.threshold --origin
shmorby config path
```

A successful change is persisted to the YAML file selected in this order:
`--config`, an existing `./shmorby.yaml`, then the user config file.
`--file` explicitly selects a target. The system config is never writable.
The patch changes only the requested YAML node, preserving unrelated
comments, blank lines, indentation, key order, and line endings. Writes use
a sibling OS lock and atomic replacement. If the file changed since load,
a change to the same key is rejected unless `--force`; unrelated edits are
preserved. A failed disk write does not undo a successful live update and
reports `applied; NOT saved`.

Live keys update the relevant components immediately. Other keys are
persisted and marked `restart to apply` in the response and `/help`.
`/set --session <path> <value>` opts out of persistence. Literal secrets
are session-only unless `/set --save` is explicit; `config set` is itself
an explicit save. Secret values are never shown in help or included in
audit records or `config.updated` events. Secret-bearing files use mode
`0600`; newly created config directories use mode `0700`.

Provider, model, and agent changes also update session metadata. New
sessions use YAML defaults; resumed sessions prefer their stored metadata.
Configuration remains in YAML. SQLite is used for sessions, executions,
approvals, audit, and memory, not as a second config store.

---

## 12. TUI Design (bubbletea)

The optional Herdr reporter subscribes to the same backend events used by
the TUI and REPL:

```text
input.accepted                 -> working
approval.requested             -> blocked (tool name only)
approval.decided/approval.expired -> working
message.created                -> idle
input.cancelled/input.failed   -> idle
```

Herdr reporting is asynchronous and only active when `HERDR_ENV=1` and
its pane and binary environment variables are set.

Bottom-anchored layout, inspired by Claude Code CLI and OpenCode:

```
  [scrollable output pane — agent replies, tool output]
  ──── 💭 thinking (5s · 412 tokens) ────────────
  [collapsible thinking / log section]
  ────────────────────────────────────────────────
  ❯ deploy nginx reverse proxy for app on :8080
  ────────────────────────────────────────────────
    agent: operate │ provider: ollama │ model: llama3.2
    /help  /quit  /reset  /model  /agent  /scope  /memory
```

**Key TUI features**:
- Markdown rendering via glamour (syntax-highlighted code, styled headers)
- Paged `/help` overlay — PgUp/PgDn page, Up/Down scroll, Home/End jump
- Collapsible thinking block (`ctrl+t`)
- Collapsible log section (`ctrl+l`) — slog entries in viewport
- Slash-command autocomplete, command palette (`ctrl+p`)
- Reverse-i-search (`ctrl+r`, `ctrl+s` cycles backward)
- Reserved @-reference hooks (`tui.nav.references` is parsed but no
  sources are populated yet)
- !-prefixed raw shell commands (bypass LLM)
- Multi-session tab bar
- Scroll acceleration, selection copy/paste
- Single overlay priority table (`halt > help > permission > secret >
  palette > search > completion`) drives key routing, render order,
  and height; help replaces the frame
- Per-entry render cache keyed by viewport width and selection state;
  only changed entries re-render, and cached line spans resolve
  drag-copy selections
- Inline mode commits finished output to the terminal's native
  scrollback: entries that leave the top of the viewport are printed
  once (`tea.Println`) and dropped from the live frame, so tmux/herdr
  copy mode, wheel scroll, and the outer terminal's pager can reach
  the transcript. The frame stays exactly one screen tall, so the
  renderer's scroll math is unchanged
- `tui.fullscreen` runs on the alternate screen, which has no
  scrollback; `/tui` (and `/set tui.fullscreen`) switch screens live
  with `tea.EnterAltScreen`/`tea.ExitAltScreen`
- Multiplexer/remote-friendly input: `ctrl+j` (and `shift+enter` where
  the terminal reports extended keys) inserts a newline without
  submitting, for tmux/Screen/SSH setups that cannot distinguish
  `shift+enter`
- Output selection mode: `g`/`G` jump to top/bottom, `j`/`k` scroll
  by line, `d`/`u` (or `ctrl+d`/`ctrl+u`) half-page; entered by mouse
  click/drag when mouse tracking is enabled
- Mouse tracking off by default (`tui.mouse`); when enabled, the TUI
  captures wheel and click-drag events, bypassing native/tmux
  copy-mode selection unless `shift` is held
- OSC-52 clipboard copies are wrapped in a tmux DCS passthrough
  envelope when `$TMUX` is set (tmux needs `set -g allow-passthrough
  on`)
- Catppuccin themes (mocha, latte, frappe, macchiato, minimal) plus
  external theme files (`tui.theme_files`) — each file defines named
  color palettes selectable via `tui.theme`; see README "Theming"
- Fullscreen mode (no flicker) vs `--no-tui` plain REPL
- `--no-tui` REPL features ANSI markdown rendering, streaming
  spinners, and structured permission prompts via `internal/agent/stdout.go`

---

## 13. Tools

Ops-oriented core; file and search tools are also registered in
operate mode:

| Tool | Args | Notes |
|------|------|-------|
| shell | command, cwd, timeout | 120s default; 100 MiB stream cap |
| ssh | host, user, command | Key-based, `BatchMode=yes` |
| sudo | command | Auth via `tools.sudo.auth`; gated by config |
| aws | args array | Respects AWS env, gated by config |
| find | path, pattern, type, max_depth | Glob search, no shell find; anchored to project root |
| task | tasks[], parallel | Subagent dispatch; own session + inherited perms |
| websearch | query, max_results | SearXNG or Exa backend |
| webfetch | url, max_bytes | HTTP fetch; SSRF guard; max 64 KiB |
| ledger_get | section | Read-only ledger read (diagnose/operate) |
| ledger_set | section, data | Redacted ledger write (operate) |
| mcp tools | server-defined | `<server>_<tool>` from `mcp.servers` |
| file_read | path, offset, limit | Line-numbered reads (operate/code) |
| file_edit | path, old, new | Single-occurrence replacement (operate/code) |
| file_write | path, content | Create/overwrite; parent dirs (operate/code) |
| grep | pattern, path, include | Regex search; 500-result cap (operate/code) |

`shell`, `ssh`, `sudo`, and `aws` output is capped by
`context.max_tool_output_bytes` (0 = unlimited); the hard stream buffer
is 100 MiB. File and search tools resolve paths against the project
root.

### Subagents (`task` tool)

The `task` tool dispatches independent subtasks to subagents, optionally
in parallel (`parallel: true`, up to 5 concurrent). Each subtask gets
its own agent session with tool access filtered by the parent session's
permission constraints (`FilterByPerm`) and the same provider/model.
Results are returned as a JSON array of per-task outputs. Gated by
`permission.task` (default `ask`); subagent runs are recorded in the
audit DB and surfaced as child tabs in the TUI.

**Timeout protection**: subtask dispatch enforces timeout
guards to prevent indefinite hangs:
- **Per-subtask timeout** (`tools.subtask_timeout`): caps how long
  each subtask can run before context cancellation. When set to 0
  (default), derived from `tools.timeout × max_tool_iterations × 2`.
- **Total timeout** (`TaskOrchestrator.TotalTimeout`): hard upper
  bound on the entire `wg.Wait()` duration. Takes precedence over
  per-subtask timeout.
- Subagents never receive the parent's permission callback (stdin
  reads from parallel goroutines would deadlock the terminal).

### MCP servers

Shmorby connects to Model Context Protocol servers configured under
`mcp.servers`, performs the MCP handshake, and registers each discovered
tool as `<server>_<tool>`. Each server is either a subprocess
(`command`, `args`, `env`) or a remote streamable HTTP endpoint
(`url`, `headers`); exactly one of `command` or `url` must be set.
Header values support `${VAR}` env substitution so secrets stay out of
the config file and are never logged. Gated by `permission.mcp` (default
`ask`). Servers that send `tools/list_changed` notifications are
re-listed automatically. Subprocess servers stay alive for the
session: the context owning the child is only cancelled on startup
failure, so `Shutdown` (and process exit) is what ends the server.

The OpenAI provider caps each request at 128 tools (a platform limit),
keeping built-in tools ahead of MCP tools and logging when excess
tools are dropped. Spread across many MCP servers, a large tool count
can therefore exceed the cap; disable unused servers to stay within it.

### Websearch and Webfetch

Both tools are **disabled by default** and available in all agent
modes when enabled.

**websearch** dispatches to one of two backends:

| Backend | Auth | Notes |
|---------|------|-------|
| SearXNG (default) | None (local) | Requires JSON output format enabled |
| Exa | `exa_api_key` | Cloud API, no local setup |

**SearXNG requirements**: The instance must have JSON format enabled
in `settings.yml`:

```yaml
search:
  formats:
    - html
    - json
```

The tool appends `&format=json` to the query URL. Without JSON
enabled, SearXNG returns HTML and parsing fails.

**webfetch** enforces SSRF protection:
- Blocks private/loopback IPs (127.0.0.1, 10.x, 172.16-31.x, 192.168.x)
- Resolves hostnames and checks all IPs at connection time via
  custom `DialContext` (closes TOCTOU gap from DNS rebinding)
- CheckRedirect validates IPs on every redirect hop
- Default max: 64 KiB, absolute max: 1 MiB
- Configurable timeout (default 120s via `tools.timeout`),
  strips null bytes from response

**Command timeout ceiling** (shell, ssh, sudo, aws): per-call
`timeout_seconds` is clamped to 3600s (1 hour) to prevent resource
exhaustion attacks.

**Web search flow**: Operate and diagnose modes include `websearch`
and `webfetch` alongside shell/ssh/sudo/aws tools. Chat mode filters
to only `websearch` and `webfetch`. When the model calls `websearch`,
the tool dispatches to the configured backend (SearXNG or Exa), parses
the JSON response, and returns formatted results (title, snippet, URL).
The `webfetch` tool fetches a page body directly. Both use Go's
`net/http` with a configurable timeout.

---

## 14. Environment Ledger

The encrypted environment ledger (`internal/ledger`) persists
cross-session knowledge: known hosts, roles, credential locations,
past incidents, open tickets. Every session starts with this context
instead of discovering from scratch.

**Storage layout** (paths via `internal/xdg`):
- Unix: `~/.local/share/shmorby/ledger.json.age` — encrypted JSON
- Unix: `~/.local/share/shmorby/ledger.key` — age x25519 identity
  (0600)
- Unix: `~/.local/share/shmorby/ledger.lock` — flock for concurrency
- Windows: `%LOCALAPPDATA%\shmorby\ledger.json.age` — encrypted JSON
- Windows: `%LOCALAPPDATA%\shmorby\ledger.key` — age x25519 identity
  (0600 best-effort, inherited ACL)
- Windows: `%LOCALAPPDATA%\shmorby\ledger.lock` — LockFileEx for
  concurrency

**Data model**: section-keyed store (`map[string]json.RawMessage`)
so output stays jq-friendly. Well-known sections include `hosts`,
`incidents`, `tickets`, but any section name is accepted.

**Concurrency**: exclusive `flock` (Unix) / `LockFileEx` (Windows)
on a separate lock file serialises read-modify-write across
processes. The lock is held for the duration of the CLI command.

**Size limits**: writes are capped at 64 KiB per section and 100
sections. Reads enforce matching bounds — an encrypted file over
12 MiB or a decrypted payload over 10 MiB is rejected instead of
loaded into memory.

**Atomic write**: `os.WriteFile` to `ledger.json.age.tmp` then
`os.Rename` (same pattern as `config/migrate.go`; Windows retries
with `Remove`+`Rename` on sharing violation).

**Encryption**: age x25519 (filippo.io/age). The key is generated
on first use and stored with chmod 0600. Data is never written in
plaintext.

**CLI**: `shmorby ledger list|get|set|delete <section>`. The CLI
enforces the same size caps and secret redaction as the agent tool.

**Agent tools** (when `ledger.enabled: true`, the default):
- `ledger_get` — reads a section; read-only, available in diagnose
  mode for consulting known-good state during troubleshooting
- `ledger_set` — writes a section; operate-level permission (mutating,
  subject to rules/"ask"); payloads are redacted via `internal/redact`
  before storage to prevent secret leakage

**Redaction**: tool output is redacted via `redact.SecretString()` in
`processToolCall()` before being returned to the LLM context. This
prevents the LLM provider (OpenAI, OpenRouter, OpenCode Zen) from
receiving credentials captured in tool output (e.g., `env`,
`cat /etc/shadow`, `kubectl get secret`). The raw output is still
emitted to the UI for user visibility. Audit logs and memory stores
apply the same redaction independently via `internal/redact`. The
redaction engine walks the decoded JSON tree (`redact.JSONData`):
values under secret-named keys (`password`, `api_key`, `secret`,
`token`, ...) are replaced with `[REDACTED]`, remaining string values
are pattern-matched (AKIA keys, Bearer tokens, ...), and numeric
precision is preserved. Unlike regex-on-text redaction, stored data
always remains valid JSON. Both the agent tool and the CLI apply the
same redaction, and `ledger_set` writes are audited (section +
redacted payload).

**Context injection**: at session start, the ledger is opened and a
compact "Known environment (ledger):" block is formatted and injected
into the system prompt (after memory context), budgeted by
`ledger.context_budget` (default 2048 bytes; `0` = unlimited). This
gives new sessions immediate access to discovered facts without
re-discovery. `ledger.enabled` is read at startup and is not
overrideable via `/set`: edit the config and restart (tools are
registered and context is precomputed when the session starts).

**Size caps**: max 64 KB JSON per section, max 100 sections. Oversized
writes fail with a clear error instead of corrupting the ledger.

**Concurrency**: agent tools open the ledger per call (lock held only
for the duration of the tool call), so concurrent `shmorby ledger get`
while the agent runs does not block beyond one call.

---

## 14b. Self-Diagnostics (`shmorby doctor` + structured health)

Degraded tooling is detected and surfaced instead of producing a
confusing downstream failure.

**Package `internal/health`**:

- **Preflights**: `sudo -n true` (then mode-aware readiness for
  `prompt`/`file`/`askpass` without validating credentials), ssh
  reachability (`LookPath` +
  `ssh -V`), provider API reachability (ollama/openai/openrouter
  base URLs), web fetch (`https://example.com`), local exec sanity
  (`echo ok`), and aws CLI presence. `shmorby doctor` also runs the
  memory, ledger, audit, config, and XDG integrity checks, prints a
  table (`CHECK  STATUS  DURATION  DETAILS`) on demand, and exits
  non-zero when any check is degraded/missing.
- **Normalized failure**: `Degraded{Tool string; Reason string; ` +
  `Duration time.Duration}` wraps external-call sites: `OSExecutor.Run`
  (`internal/exec/exec.go`), `SSHTool.Run`, `AWSTool`, `SudoTool`,
  and web tools. `context.DeadlineExceeded` → `"timeout"`,
  auth failures → `"auth/creds"`, missing binary → `"missing"`,
  `unreachable` for dial/host errors, else `"error"`. Implements
  `Unwrap` so `errors.Is/As` still works.
- **Surfacing**: the agent loop (`internal/agent`) collects
  `*health.Degraded` during a turn and prefixes the final assistant
  text with `> ⚠ degraded tooling detected — run ` + "`shmorby doctor`" +
  ` for details` plus per-tool reasons. Thin wrapper; no behavior
  change to successful paths.

---

## 15. Key Design Decisions

- **Go over Python/Node**: performance for shell execution, single
  binary, stdlib-first
- **Shell over file tools (default)**: models a sysadmin's actual
  workflow; `code` mode adds file tools as an opt-in extension
- **Provider-agnostic via interface**: swap LLMs without agent logic
  changes
- **Project root anchoring (code mode)**: launch CWD becomes the
  project root for file tools; paths outside the root are blocked unless
  allowlisted via `code.allowed_patterns`. Blocked patterns (.git/, etc.)
  are always rejected. `file_read` rejects non-regular/oversized files;
  `file_edit` writes atomically. Operate/diagnose shell work remains
  rootless (run from anywhere); `find` searches are confined to the
  project root whenever the tool is enabled.
- **API-fetched model info**: context windows adapt to the actual model,
  no hardcoding (exception: OpenAI ships a builtin registry of known
  context windows because its API omits `context_length`; Ollama
  similarly omits `context_length` for most models)
- **Local-first memory**: SQLite + chromem-go, no external services, no
  data leaks
- **Explicit provider transport routing**: OpenAI, OpenRouter, and
  OpenCode Zen select Chat Completions or Responses by config and
  model capability instead of guessing from errors; Responses requests
  set `store: false`, and tool capability is validated before the
  request
- **Glob-based permission rules**: familiar pattern, expressive without
  regex complexity


