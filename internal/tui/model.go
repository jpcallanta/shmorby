// Package tui implements the Bubbletea-based terminal UI.
package tui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"shmorby/internal/agent"
	"shmorby/internal/approval"
	"shmorby/internal/backend"
	"shmorby/internal/config"
	ctxcomp "shmorby/internal/context"
	"shmorby/internal/exec"
	"shmorby/internal/execution"
	"shmorby/internal/llm"
	"shmorby/internal/memory"
	"shmorby/internal/secret"
	"shmorby/internal/session"
	"shmorby/internal/tools"
	"shmorby/internal/tui/history"
	"shmorby/internal/util"
)

// Messages sent through the Bubbletea update loop.
type submitMsg struct{ text string }
type agentReplyMsg struct {
	text          string
	memoryEntries int
}
type toolStatusMsg struct {
	name   string
	status string
}
type errorMsg struct{ err error }
type outputMsg struct{ text string }
type spinnerTickMsg struct{}

// Streaming messages.
type streamDeltaMsg struct {
	delta string
}
type streamDoneMsg struct{}

// Permission messages.
type permissionResultMsg struct {
	choice PermissionChoice
}
type permissionReqMsg struct {
	prompt PermissionPrompt
}
type permissionExpiredMsg struct {
	id string
}
type executionCancelMsg struct {
	errs []error
}

// settleMsg signals that the stream settle timer has expired.
type settleMsg struct{}

// screenSettledMsg reports that a queued alt-screen switch was applied.
type screenSettledMsg struct{}

// spinnerStopMsg stops the spinner after output is rendered.
type spinnerStopMsg struct{}

// agentModeChangedMsg signals that the agent mode was switched.
type agentModeChangedMsg struct {
	mode string
}

// Logging messages.
type logEntryMsg struct {
	entry LogEntry
}
type thinkingDeltaMsg struct {
	delta string
}
type thinkingEndMsg struct{}
type setLogLevelMsg struct {
	level slog.Level
}
type agentEventMsg struct {
	event agent.AgentEvent
}
type backendEventMsg struct {
	event backend.Event
}

// subagentEventMsg notifies the TUI about subagent lifecycle events.
type subagentEventMsg struct {
	event tools.SubagentEvent
}

// Carries an asynchronous model catalog result into the update loop.
type modelCatalogMsg struct {
	generation uint64
	platform   string
	models     []llm.ModelSummary
	err        error
}

// Carries a debounced catalog request into the update loop.
type modelCatalogFetchMsg struct {
	generation uint64
	platform   string
}

// Carries asynchronously fetched model capability information.
type modelInfoMsg struct {
	platform string
	model    string
	info     llm.ModelInfo
	err      error
}

// modelSelectorPane identifies the active selector pane.
type modelSelectorPane int

const (
	selectorPlatform modelSelectorPane = iota
	selectorModel
	selectorReasoning
)

// outputEntry is a single line in the scrollable output pane.
type outputEntry struct {
	kind string // "user", "agent", "tool", "error", "image", "memory"
	text string
	// printed marks an entry already written to the terminal's native
	// scrollback. Such entries are no longer part of the live frame in
	// inline mode; the scrollback is their permanent home.
	printed bool
}

// renderedEntry caches the styled form of one output entry for a given
// viewport width and selection state.
type renderedEntry struct {
	text  string
	width int
	sel   bool
}

// pendingImage is an image attached to the next user message.
// Dimensions are captured at attach time for the chip display.
type pendingImage struct {
	data   llm.ImageData
	width  int
	height int
}

// maxImageBytes caps a single attached image at 20 MiB, matching
// OpenAI's per-image upload limit.
const maxImageBytes = 20 << 20

// overlay identifies an overlay in the shared priority table.
type overlay int

const (
	ovHalt overlay = iota
	ovHelp
	ovPermission
	ovSecret
	ovPalette
	ovModelSelector
	ovSearch
	ovCompletion
)

// Highest priority first; keys, rendering, and height use this order.
var overlayOrder = []overlay{
	ovHalt, ovHelp, ovPermission, ovSecret, ovPalette,
	ovModelSelector, ovSearch, ovCompletion,
}

// Model is the top-level Bubbletea model.
type Model struct {
	// Input
	textarea textarea.Model

	// Output
	output   []outputEntry
	rendered []renderedEntry
	viewport ViewportModel

	// Last content pushed to the viewport; guards redundant SetContent.
	vpContent string

	// Forces one SetContent even when the new content is unchanged.
	vpDirty bool

	// Number of entries re-rendered by the last syncViewport pass.
	// Exposed for tests only.
	rendersThisFrame int

	// Rendered line count of the last syncViewport pass, used to decide
	// which entries have scrolled out of the viewport.
	vpLines int

	// Command queued by a slash command that switches screens.
	screenCmd tea.Cmd

	// Set while an alt-screen exit is pending; committing before the
	// exit lands would drop the queued lines.
	holdCommit bool

	// Streaming
	streamBuf StreamBuffer

	// Spinner
	spinner    SpinnerModel
	startTime  time.Time
	tokensDown int

	// State
	running    bool
	fullscreen bool
	width      int
	height     int

	// Agent
	backend       backend.Backend
	backendEvents <-chan backend.Event
	activeInputID string
	provider      llm.Provider
	session       *session.Session
	mode          string
	scope         string
	model         string
	override      string
	scopeInfo     ScopeInfo

	// Theme
	theme Theme

	// Context cancel
	cancel context.CancelFunc

	// Durable execution manager (nil = persistence disabled).
	executions *execution.Manager

	// Slash-command completion
	complEngine    *CompletionEngine
	complMatches   []CompletionCommand
	complIdx       int
	showCompletion bool

	// Permission prompt
	permission *PermissionPrompt

	// Out-of-band credential prompt
	secretPrompt     *SecretPrompt
	secretInput      textinput.Model
	secretReqChan    chan SecretPrompt
	secretExpireChan chan string

	// Current tool being executed
	currentTool       string
	currentToolStatus string

	// Output selection
	copyNotify     string
	copyNotifyTime time.Time

	// Pending image attachments (clipboard paste)
	pendingImages []pendingImage

	// Configuration
	glamourEnabled bool
	scrollLines    int

	// Stream settle timer
	settleTimer *time.Timer

	// Memory
	memoryStore memory.Store
	retriever   *memory.Retriever

	// Context compression
	compressor *ctxcomp.Compressor
	modelInfo  llm.ModelInfo
	ctxStats   *CtxStats

	// Pending actions for confirmation prompts
	pendingClearMemory bool
	haltPrompt         bool

	// Navigation components
	modeSwitcher    *ModeSwitcher
	referenceEngine *ReferenceEngine
	shellCmdHandler *ShellCmdHandler
	scrollAccel     *ScrollAcceleration
	commandPalette  *CommandPalette
	inputHistory    *history.History
	reverseSearch   *history.ReverseISearch
	tabBar          *TabBar

	// Logging
	logEntries           []LogEntry
	logExpanded          bool
	logLevel             slog.Level
	thinking             ThinkingBuffer
	thinkingExpanded     bool
	logChan              chan LogEntry
	logMaxEntries        int
	logDisplayLimit      int
	logCollapse          bool
	logCollapseThreshold int
	logHandler           *TUILogHandler

	// Subagent event channel (child session lifecycle from orchestrator).
	subagentEventChan chan tools.SubagentEvent

	// Help overlay
	showHelp *HelpModel

	// Interactive permission prompts
	permissionReqChan    chan PermissionPrompt
	permissionExpireChan chan string
	approvals            *approval.Service
	toolRules            map[string]*tools.RuleSet

	// Runtime config overrides.
	configOverrider *agent.ConfigOverrider

	// Runtime platform/model selector.
	selectorVisible          bool
	selectorPane             modelSelectorPane
	selectorPlatform         string
	selectorPlatformChanged  bool
	selectorModel            string
	selectorReasoning        string
	selectorReasoningChanged bool
	selectorModels           []llm.ModelSummary
	selectorPlatformFilter   string
	selectorModelFilter      string
	selectorReasoningFilter  string
	selectorLoading          bool
	selectorCancel           context.CancelFunc
	selectorError            string
	selectorGeneration       uint64

	// Child subagent sessions keyed by session ID.
	childSessions map[string]*session.Session

	// Subagent orchestrator for permission propagation.
	orchestrator *tools.TaskOrchestrator

	// Backup of parent output entries for tab switching.
	parentOutput []outputEntry

	// Async status description generator.
	statusGen *agent.StatusGenerator

	// Pre-formatted ledger context for injection.
	ledgerCtx string

	// Resolved project directory for the env hint (empty = default).
	projectRoot string
}

// CtxStats holds compression and token usage statistics for display.
type CtxStats struct {
	EstimatedTokens   int
	ContextWindow     int
	Compressions      int
	Mode              string
	Fallback          bool
	OffloadedMessages int
	StorageUsedBytes  int64
}

// ScopeInfo holds scope metadata for the /scope command.
type ScopeInfo struct {
	PrimaryPath  string
	Instructions []string
	TotalBytes   int
}

// Config holds dependencies for creating the TUI model.
type Config struct {
	Backend        backend.Backend
	BackendEvents  <-chan backend.Event
	Provider       llm.Provider
	Session        *session.Session
	Mode           string
	Scope          string
	Model          string
	Override       string
	Fullscreen     bool
	ThemeName      string
	ScopeInfo      ScopeInfo
	GlamourEnabled bool
	ScrollLines    int
	FollowMode     bool
	MemoryStore    memory.Store
	Retriever      *memory.Retriever
	Compressor     *ctxcomp.Compressor
	ModelInfo      llm.ModelInfo

	// Navigation config
	Shell       string
	PermLevel   string
	HistorySize int

	// ToolTimeout is the default timeout in seconds for tool calls.
	ToolTimeout int

	// Logging config
	LogEnabled           bool
	LogDefaultLevel      string
	LogMaxEntries        int
	LogDisplayLimit      int
	LogCollapse          bool
	LogCollapseThreshold int
	LogChan              chan LogEntry
	LogHandler           *TUILogHandler

	// Per-tool permission rule sets
	ToolRules map[string]*tools.RuleSet

	// Runtime config overrides.
	ConfigOverrider *agent.ConfigOverrider

	// Subagent lifecycle events channel (nil = no TUI tracking).
	SubagentEventChan chan tools.SubagentEvent

	// Subagent orchestrator for permission propagation.
	Orchestrator *tools.TaskOrchestrator

	// Durable execution manager (nil = no execution tracking).
	Executions *execution.Manager

	// Shared durable approval service.
	Approvals *approval.Service

	// Async status description generator (nil = random text).
	StatusGen *agent.StatusGenerator

	// Pre-formatted ledger context for injection.
	// Empty string disables ledger context injection.
	LedgerCtx string

	// ProjectRoot is the resolved project directory for the
	// environment hint in the system prompt (empty = default).
	ProjectRoot string
}

// Creates a Bubbletea model ready to run.
func NewModel(cfg Config) Model {
	theme := GetTheme(cfg.ThemeName)
	vp := NewViewport(80, 20)

	ta := textarea.New()
	ta.Placeholder = ""
	ta.ShowLineNumbers = false
	ta.SetHeight(1)
	ta.SetWidth(80)
	ta.Focus()

	ta.KeyMap.InsertNewline = key.NewBinding(
		key.WithKeys("shift+enter", "ctrl+j"),
		key.WithHelp("shift+enter", "newline"),
	)

	if !cfg.FollowMode {
		vp.SetFollowMode(false)
	}
	scrollLines := cfg.ScrollLines
	if scrollLines <= 0 {
		scrollLines = 5
	}
	histSize := cfg.HistorySize
	if histSize <= 0 {
		histSize = 100
	}

	ms := NewModeSwitcher()
	mode := cfg.Mode

	if mode == "" {
		mode = "operate"
	}

	ms.SetCurrent(mode)

	h := history.New(histSize)
	cp := NewCommandPalette()
	cp.AddItem(CommandItem{
		Name: "quit", Slash: "/quit", Description: "Exit shmorby",
	})
	cp.AddItem(CommandItem{
		Name: "reset", Slash: "/reset", Description: "Clear session history",
	})
	cp.AddItem(CommandItem{
		Name: "model", Slash: "/model",
		Description: "Choose platform and model",
	})
	cp.AddItem(CommandItem{
		Name: "platform", Slash: "/platform",
		Description: "Choose a provider or model route",
	})
	cp.AddItem(CommandItem{
		Name: "agent", Slash: "/agent", Description: "Switch agent mode",
	})
	cp.AddItem(CommandItem{
		Name: "scope", Slash: "/scope", Description: "Show scope files",
	})
	cp.AddItem(CommandItem{
		Name: "memory", Slash: "/memory", Description: "Memory management",
	})
	cp.AddItem(CommandItem{
		Name: "context", Slash: "/context", Description: "Context stats",
	})
	cp.AddItem(CommandItem{
		Name: "executions", Slash: "/executions",
		Description: "List durable executions",
	})
	cp.AddItem(CommandItem{
		Name: "cancel", Slash: "/cancel",
		Description: "Cancel an execution by id",
	})
	cp.AddItem(CommandItem{
		Name: "help", Slash: "/help", Description: "Show help",
	})
	cp.AddItem(CommandItem{
		Name: "config", Slash: "/config",
		Description: "Show the config write target",
	})
	cp.AddItem(CommandItem{
		Name: "set", Slash: "/set", Description: "Set and persist config",
	})
	cp.AddItem(CommandItem{
		Name: "unset", Slash: "/unset", Description: "Remove config value",
	})

	// Parse default log level.
	logLevel := slog.LevelInfo
	switch cfg.LogDefaultLevel {
	case "debug":
		logLevel = slog.LevelDebug
	case "warn":
		logLevel = slog.LevelWarn
	case "error":
		logLevel = slog.LevelError
	}

	logChan := cfg.LogChan
	if logChan == nil {
		logChan = make(chan LogEntry, 100)
	}

	logMax := cfg.LogMaxEntries
	if logMax <= 0 {
		logMax = 100
	}
	logDisplay := cfg.LogDisplayLimit
	if logDisplay <= 0 {
		logDisplay = 20
	}
	logThreshold := cfg.LogCollapseThreshold
	if logThreshold <= 0 {
		logThreshold = 5
	}
	completion := NewCompletionEngine()
	if cfg.ConfigOverrider != nil {
		completion.SetConfigValues(cfg.ConfigOverrider.Config())
	}

	return Model{
		backend:         cfg.Backend,
		backendEvents:   cfg.BackendEvents,
		textarea:        ta,
		viewport:        vp,
		theme:           theme,
		provider:        cfg.Provider,
		session:         cfg.Session,
		mode:            mode,
		scope:           cfg.Scope,
		model:           cfg.Model,
		override:        cfg.Override,
		fullscreen:      cfg.Fullscreen,
		scopeInfo:       cfg.ScopeInfo,
		complEngine:     completion,
		glamourEnabled:  cfg.GlamourEnabled,
		scrollLines:     scrollLines,
		memoryStore:     cfg.MemoryStore,
		retriever:       cfg.Retriever,
		compressor:      cfg.Compressor,
		modelInfo:       cfg.ModelInfo,
		modeSwitcher:    ms,
		referenceEngine: NewReferenceEngine(),
		shellCmdHandler: NewShellCmdHandler(
			exec.OSExecutor{}, cfg.Shell, mode, cfg.PermLevel,
		),
		scrollAccel:          NewScrollAcceleration(),
		commandPalette:       cp,
		inputHistory:         h,
		reverseSearch:        history.NewReverseISearch(h),
		tabBar:               NewTabBar("default", "default"),
		logChan:              logChan,
		logLevel:             logLevel,
		logExpanded:          !cfg.LogCollapse,
		logMaxEntries:        logMax,
		logDisplayLimit:      logDisplay,
		logCollapse:          cfg.LogCollapse,
		logCollapseThreshold: logThreshold,
		logHandler:           cfg.LogHandler,
		subagentEventChan:    cfg.SubagentEventChan,
		orchestrator:         cfg.Orchestrator,
		executions:           cfg.Executions,
		permissionReqChan:    make(chan PermissionPrompt),
		permissionExpireChan: make(chan string, 1),
		secretInput:          newSecretInput(),
		secretReqChan:        make(chan SecretPrompt),
		secretExpireChan:     make(chan string, 1),
		approvals:            cfg.Approvals,
		toolRules:            cfg.ToolRules,
		showHelp:             NewHelpModel(),
		configOverrider:      cfg.ConfigOverrider,
		childSessions:        make(map[string]*session.Session),
		statusGen:            cfg.StatusGen,
		ledgerCtx:            cfg.LedgerCtx,
		projectRoot:          cfg.ProjectRoot,
	}
}

// Keeps m.mode, modeSwitcher, and shell guard aligned as single
// source of truth. Returns false if mode is unknown.
func (m *Model) setMode(mode string) bool {
	if !m.modeSwitcher.SetCurrent(mode) {
		return false
	}

	m.mode = mode
	m.shellCmdHandler.SetMode(mode)
	m.syncViewport()

	return true
}

// Returns the initial command (no-op) plus a log listener when
// the log channel is configured.
func (m Model) Init() tea.Cmd {
	var cmds []tea.Cmd
	cmds = append(cmds, tea.HideCursor)
	if m.logChan != nil {
		cmds = append(cmds, m.listenLogChan())
	}
	if m.backendEvents != nil {
		cmds = append(cmds, m.listenBackendEvents())
	}
	if m.subagentEventChan != nil {
		cmds = append(cmds, m.listenSubagentEvents())
	}
	cmds = append(cmds, m.listenPermissionReqs())
	cmds = append(cmds, m.listenPermissionExpirations())
	cmds = append(cmds, m.listenSecretReqs())
	cmds = append(cmds, m.listenSecretExpirations())
	return tea.Batch(cmds...)
}

// Reads from the log channel and returns entries as
// bubbletea messages. Returns a follow-up command to keep listening.
func (m Model) listenLogChan() tea.Cmd {
	return func() tea.Msg {
		entry, ok := <-m.logChan
		if !ok {
			return nil
		}
		return logEntryMsg{entry: entry}
	}
}

// Reads backend events and returns one as a bubbletea message.
func (m Model) listenBackendEvents() tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-m.backendEvents
		if !ok {
			return nil
		}
		return backendEventMsg{event: ev}
	}
}

// Dispatches a message without the scrollback commit step. Handlers that
// forward synthetic messages use it so a commit only runs once, in the
// outer Update pass.
func updateModel(model Model, msg tea.Msg) (Model, tea.Cmd) {
	updated, cmd := model.update(msg)
	if next, ok := updated.(Model); ok {
		return next, cmd
	}

	return model, cmd
}

// Reads from the subagent event channel and
// returns events as bubbletea messages. Returns a follow-up command.
func (m Model) listenSubagentEvents() tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-m.subagentEventChan
		if !ok {
			return nil
		}
		return subagentEventMsg{event: ev}
	}
}

// Reads from the permission request channel and
// returns prompts as bubbletea messages. Returns a follow-up command.
func (m Model) listenPermissionReqs() tea.Cmd {
	return func() tea.Msg {
		prompt, ok := <-m.permissionReqChan
		if !ok {
			return nil
		}
		return permissionReqMsg{prompt: prompt}
	}
}

// Reads a timeout event for the active approval prompt.
func (m Model) listenPermissionExpirations() tea.Cmd {
	return func() tea.Msg {
		id, ok := <-m.permissionExpireChan
		if !ok {
			return nil
		}
		return permissionExpiredMsg{id: id}
	}
}

// Handles incoming messages and key events, then commits finished
// entries to the terminal's scrollback.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	updated, cmd := m.update(msg)
	next, ok := updated.(Model)
	if !ok {
		return updated, cmd
	}

	return next, tea.Batch(cmd, next.commitFinished())
}

// Dispatches a single message to the matching handler.
func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		wasNew := m.viewport.NewContent()
		m.width = msg.Width
		m.height = msg.Height
		m.viewport.SetWidth(msg.Width)
		m.textarea.SetWidth(msg.Width)
		m.textarea.SetHeight(m.inputLineHeight())
		m.syncViewport()
		if !wasNew {
			m.viewport.SetNewContent(false)
			m.ensureLayout()
		}

		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.MouseMsg:
		selectionWasActive := m.viewport.SelectionMode()
		m.viewport.MouseMsg(msg)
		if m.viewport.SelectionMode() && !selectionWasActive {
			m.textarea.Blur()
		}
		if m.viewport.SelectionMode() {
			_, _, active := m.viewport.DragSelection()
			if active || m.viewport.IsDragging() {
				m.syncViewport()
			}
		}
		return m, nil

	case submitMsg:
		return m.handleSubmit(msg.text)

	case modelCatalogFetchMsg:
		if !m.selectorVisible ||
			msg.generation != m.selectorGeneration ||
			msg.platform != m.selectorPlatform {
			return m, nil
		}
		return m, m.fetchSelectorModels()

	case modelCatalogMsg:
		if !m.selectorVisible ||
			msg.generation != m.selectorGeneration ||
			msg.platform != m.selectorPlatform {
			return m, nil
		}
		m.selectorLoading = false
		m.selectorCancel = nil
		m.selectorError = ""
		if msg.err != nil {
			m.selectorPlatformChanged = false
			m.selectorModels = nil
			m.selectorError = fmt.Sprintf(
				"models unavailable: %v; keeping current model; "+
					"ctrl+r to retry",
				msg.err,
			)
			return m, nil
		}
		m.selectorModels = msg.models
		if m.selectorPlatformChanged && len(msg.models) > 0 {
			found := false
			for _, model := range msg.models {
				if model.ID == m.selectorModel {
					found = true
					break
				}
			}
			if !found {
				m.selectorModel = msg.models[0].ID
				m.selectorReasoningChanged = false
				m.refreshSelectorReasoning(true)
			}
		}
		m.selectorPlatformChanged = false
		if m.selectorModel == "" {
			models := m.filteredSelectorModels()
			if len(models) > 0 {
				m.selectorModel = models[0].ID
				m.refreshSelectorReasoning(true)
			}
		}
		return m, nil

	case modelInfoMsg:
		if m.provider == nil || m.provider.Name() != msg.platform ||
			m.model != msg.model {
			return m, nil
		}
		if msg.err != nil &&
			!errors.Is(msg.err, llm.ErrModelInfoFallback) &&
			msg.info.ToolCalling == "" {
			slog.Debug("fetch model info failed", "err", msg.err)
			return m, nil
		}
		m.modelInfo = msg.info
		if !msg.info.SupportsTools && msg.info.ToolCalling != "" {
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: "Warning: tool calling is unavailable; " +
					msg.info.ToolCalling,
			})
			m.syncViewport()
		}
		return m, nil

	case agentReplyMsg:
		m.running = false
		m.currentTool = ""
		m.currentToolStatus = ""
		m.updateCtxStats()
		// Estimate token count from reply length (~4 chars/token).
		m.tokensDown = len(msg.text) / 4
		m.textarea.Reset()
		text := msg.text
		if m.glamourEnabled {
			text = RenderMarkdown(text, m.width-2)
		}
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: text,
		})
		// Show memory indicator when memory was used.
		if msg.memoryEntries > 0 {
			memoryIndicator := fmt.Sprintf(
				"[memory: %d entries]",
				msg.memoryEntries,
			)
			m.output = append(m.output, outputEntry{
				kind: "memory",
				text: memoryIndicator,
			})
		}
		m.syncViewport()
		// Delay spinner stop so user sees output before spinner
		// disappears (prevents "frozen" perception).
		return m, tea.Batch(
			tea.Tick(
				200*time.Millisecond,
				func(_ time.Time) tea.Msg {
					return spinnerStopMsg{}
				},
			),
		)

	case settleMsg:
		return m.handleSettle()

	case spinnerStopMsg:
		m.spinner.Stop()
		return m, nil

	case screenSettledMsg:
		// The alt screen is gone; queued scrollback lines can land.
		m.holdCommit = false
		return m, nil

	case agentModeChangedMsg:
		// Legacy async path retained for external senders;
		// preferred path is synchronous via setMode with
		// immediate feedback and viewport sync.
		m.setMode(msg.mode)
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: fmt.Sprintf("Switched to %s mode.", msg.mode),
		})
		m.syncViewport()

		return m, nil

	case logEntryMsg:
		m.logEntries = append(m.logEntries, msg.entry)
		if len(m.logEntries) > m.logMaxEntries {
			m.logEntries = m.logEntries[len(m.logEntries)-m.logMaxEntries:]
		}
		if len(m.logEntries) > m.logCollapseThreshold {
			m.logExpanded = false
		}
		m.syncViewport()
		return m, m.listenLogChan()

	case thinkingDeltaMsg:
		m.thinking.AddDelta(msg.delta)
		m.syncViewport()
		return m, nil

	case thinkingEndMsg:
		m.thinking.End()
		m.syncViewport()
		return m, nil

	case setLogLevelMsg:
		m.logLevel = msg.level
		if m.logHandler != nil {
			m.logHandler.SetLevel(msg.level)
		}
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: fmt.Sprintf("Log level: %s", msg.level),
		})
		m.syncViewport()
		return m, nil

	case permissionReqMsg:
		m.permission = &msg.prompt
		return m, m.listenPermissionReqs()

	case permissionExpiredMsg:
		if m.permission != nil && m.permission.ApprovalID == msg.id {
			m.permission = nil
		}
		return m, m.listenPermissionExpirations()

	case secretReqMsg:
		if m.secretPrompt != nil {
			m.respondSecret(&msg.prompt, secret.Response{
				Err: secret.ErrUnavailable,
			})

			return m, m.listenSecretReqs()
		}
		m.secretPrompt = &msg.prompt
		m.secretInput.Reset()
		m.secretInput.Focus()
		m.textarea.Blur()

		return m, m.listenSecretReqs()

	case secretExpiredMsg:
		if m.secretPrompt != nil &&
			m.secretPrompt.ID == msg.id {
			m.secretInput.Reset()
			m.secretPrompt = nil
			m.textarea.Focus()
		}

		return m, m.listenSecretExpirations()

	case subagentEventMsg:
		ev := msg.event
		switch ev.Status {
		case "":
			if sess, ok := ev.Session.(*session.Session); ok && sess != nil {
				m.childSessions[ev.SessionID] = sess
			}
			m.tabBar.AddTab(Tab{
				ID: ev.SessionID, Label: ev.Label,
				Active: false, Spinning: true,
				IsSubagent: true, ParentID: ev.ParentID,
			})
		default:
			m.tabBar.UpdateTabStatus(ev.SessionID, ev.Status)
		}

		return m, m.listenSubagentEvents()

	case backendEventMsg:
		event := msg.event
		if event.InputID != "" && m.activeInputID != "" &&
			event.InputID != m.activeInputID {
			return m, m.listenBackendEvents()
		}
		var follow tea.Cmd
		switch event.Type {
		case backend.EventReasoningDelta:
			var data backend.DeltaEventData
			if err := json.Unmarshal(event.Data, &data); err == nil {
				m.thinking.AddDelta(data.Delta)
				m.syncViewport()
			}
		case backend.EventTextDelta:
			var data backend.DeltaEventData
			if err := json.Unmarshal(event.Data, &data); err == nil {
				if m.thinking.Active() {
					m.thinking.End()
				}
				m, follow = updateModel(m, streamDeltaMsg{delta: data.Delta})
			}
		case backend.EventMessageCreated:
			var data backend.MessageEventData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				m.activeInputID = ""
				m, follow = updateModel(m, errorMsg{err: err})
			} else {
				m.activeInputID = ""
				if m.streamBuf.Tokens() > 0 {
					updated, cmd := m.finalizeStream()
					if next, ok := updated.(Model); ok {
						m = next
					}
					if data.MemoryEntries > 0 {
						m.output = append(m.output, outputEntry{
							kind: "memory",
							text: fmt.Sprintf(
								"[memory: %d entries]",
								data.MemoryEntries,
							),
						})
						m.syncViewport()
					}
					follow = cmd
				} else {
					if m.thinking.Active() {
						m.thinking.End()
					}
					m, follow = updateModel(m, agentReplyMsg{
						text:          data.Content,
						memoryEntries: data.MemoryEntries,
					})
				}
			}
		case backend.EventInputCancelled:
			var data struct {
				Error string `json:"error"`
			}
			_ = json.Unmarshal(event.Data, &data)
			m.activeInputID = ""
			follow = func() tea.Msg {
				return errorMsg{err: errors.New(data.Error)}
			}
		case backend.EventToolStarted, backend.EventToolProgress,
			backend.EventToolEnded:
			var data backend.ToolEventData
			if err := json.Unmarshal(event.Data, &data); err == nil {
				agentType := "tool-start"
				if event.Type == backend.EventToolProgress {
					agentType = "tool-status"
				} else if event.Type == backend.EventToolEnded {
					agentType = "tool-end"
				}
				m, _ = updateModel(m, agentEventMsg{event: agent.AgentEvent{
					Type: agentType, Name: data.Tool,
					Info: data.Command, Status: data.Status,
					Output: data.Output,
				}})
			}
		}
		return m, tea.Batch(follow, m.listenBackendEvents())

	case agentEventMsg:
		switch msg.event.Type {
		case "tool-start":
			m.currentTool = msg.event.Name
			m.currentToolStatus = msg.event.Info
			m.spinner.Start("running…")
			m.output = append(m.output, outputEntry{
				kind: "tool",
				text: fmt.Sprintf(
					"$ %s", msg.event.Info,
				),
			})
			m.syncViewport()
		case "tool-status":
			// Replace generic spinner text with inference-generated
			// description when available.
			if msg.event.Status != "" {
				m.spinner.Start(msg.event.Status)
			}
		case "tool-end":
			m.spinner.Start("thinking…")
			m.output = append(m.output, outputEntry{
				kind: "tool",
				text: fmt.Sprintf(
					"%s: %s", msg.event.Name, msg.event.Info,
				),
			})
			if msg.event.Output != "" {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: msg.event.Output,
				})
			}
			m.currentTool = ""
			m.currentToolStatus = ""
			m.syncViewport()
		}
		return m, nil

	case outputMsg:
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: msg.text,
		})
		m.syncViewport()
		return m, nil

	case streamDeltaMsg:
		if m.settleTimer != nil {
			m.settleTimer.Stop()
			m.settleTimer = nil
		}
		lines := m.streamBuf.WriteToken(msg.delta)
		m.tokensDown = m.streamBuf.Tokens()
		for _, line := range lines {
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: line,
			})
		}
		m.syncViewport()
		return m, nil

	case streamDoneMsg:
		// Defer final render until stream settles (50ms since last delta).
		if m.streamBuf.SettleElapsed() < 50*time.Millisecond {
			m.settleTimer = time.NewTimer(
				50*time.Millisecond - m.streamBuf.SettleElapsed(),
			)
			return m, func() tea.Msg {
				<-m.settleTimer.C
				return settleMsg{}
			}
		}
		return m.finalizeStream()

	case toolStatusMsg:
		m.currentTool = msg.name
		m.currentToolStatus = msg.status
		m.output = append(m.output, outputEntry{
			kind: "tool",
			text: fmt.Sprintf("%s: %s", msg.name, msg.status),
		})
		m.syncViewport()
		return m, nil

	case errorMsg:
		m.running = false
		m.currentTool = ""
		m.currentToolStatus = ""
		m.output = append(m.output, outputEntry{
			kind: "error",
			text: msg.err.Error(),
		})
		m.syncViewport()
		return m, tea.Batch(
			tea.Tick(
				200*time.Millisecond,
				func(_ time.Time) tea.Msg {
					return spinnerStopMsg{}
				},
			),
		)

	case spinnerTickMsg:
		if m.running {
			m.spinner.Tick()
			return m, tea.Tick(
				100*time.Millisecond,
				func(_ time.Time) tea.Msg { return spinnerTickMsg{} },
			)
		}
		return m, nil

	case executionCancelMsg:
		for _, err := range msg.errs {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: "cancel: " + err.Error(),
			})
		}
		if len(msg.errs) > 0 {
			m.syncViewport()
		}

		return m, nil

	case permissionResultMsg:
		if m.permission != nil {
			m.permission.Choice <- msg.choice
			m.permission = nil
		}
		if m.pendingClearMemory {
			m.pendingClearMemory = false
			if msg.choice == PermissionAllow {
				m.executeMemoryClear()
			} else {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: "Memory clear cancelled.",
				})
				m.syncViewport()
			}
		}
		return m, nil
	}

	return m, nil
}

// Reports whether an overlay is active.
func (m Model) overlayActive(o overlay) bool {
	switch o {
	case ovHalt:
		return m.haltPrompt
	case ovHelp:
		return m.showHelp != nil && m.showHelp.Visible()
	case ovPermission:
		return m.permission != nil
	case ovSecret:
		return m.secretPrompt != nil
	case ovPalette:
		return m.commandPalette.Visible()
	case ovModelSelector:
		return m.selectorVisible
	case ovSearch:
		return m.reverseSearch.Visible()
	case ovCompletion:
		return m.showCompletion && len(m.complMatches) > 0
	}

	return false
}

// Returns the first active overlay that owns keyboard input.
func (m Model) keyOverlay() (overlay, bool) {
	for _, o := range overlayOrder {
		// Completion remains in the normal key switch for Tab and Enter.
		if o == ovCompletion {
			continue
		}
		if m.overlayActive(o) {
			return o, true
		}
	}

	return 0, false
}

// Routes keys to the active overlay.
func (m Model) handleOverlayKey(
	o overlay, msg tea.KeyMsg,
) (tea.Model, tea.Cmd) {
	switch o {
	case ovHalt:
		return m.handleHaltKey(msg)
	case ovHelp:
		return m.handleHelpKey(msg)
	case ovPermission:
		return m.handlePermissionKey(msg)
	case ovSecret:
		return m.handleSecretKey(msg)
	case ovPalette:
		return m.handlePaletteKey(msg)
	case ovModelSelector:
		return m.handleModelSelectorKey(msg)
	case ovSearch:
		return m.handleReverseSearchKey(msg)
	case ovCompletion:
		return m.handleCompletionKey()
	}

	return m, nil
}

// Handles keys for the halt confirmation prompt.
func (m Model) handleHaltKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "y":
		m.haltPrompt = false
		if m.cancel != nil {
			m.cancel()
		}
		m.running = false
		m.spinner.Stop()
		m.currentTool = ""
		m.currentToolStatus = ""
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: "All operations halted.",
		})
		m.syncViewport()
		if m.executions != nil {
			mgr := m.executions
			return m, func() tea.Msg {
				return executionCancelMsg{errs: mgr.CancelAll()}
			}
		}

		return m, nil
	case "n", "esc":
		m.haltPrompt = false
	}

	return m, nil
}

// Handles keys for the full-screen help overlay.
func (m Model) handleHelpKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	m.showHelp.SetContentHeight(m.helpContentHeight())
	switch msg.Type {
	case tea.KeyPgUp:
		m.showHelp.PageUp(m.height)
	case tea.KeyPgDown:
		m.showHelp.PageDown(m.height)
	case tea.KeyUp:
		m.showHelp.ScrollUp()
	case tea.KeyDown:
		m.showHelp.ScrollDown(m.height)
	case tea.KeyHome:
		m.showHelp.ScrollToTop()
	case tea.KeyEnd:
		m.showHelp.ScrollToBottom(m.height)
	default:
		m.showHelp.Hide()
	}

	return m, nil
}

// Handles keys for the permission prompt.
func (m Model) handlePermissionKey(
	msg tea.KeyMsg,
) (tea.Model, tea.Cmd) {
	var choice PermissionChoice
	switch msg.String() {
	case "y":
		choice = PermissionAllow
	case "n", "esc":
		choice = PermissionDeny
	case "a":
		choice = PermissionAllowAll
	default:
		return m, nil
	}

	return m, func() tea.Msg {
		return permissionResultMsg{choice: choice}
	}
}

// Handles Escape by dismissing one overlay before lower-priority state.
func (m Model) handleEsc(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	for _, o := range overlayOrder {
		if m.overlayActive(o) {
			return m.handleOverlayKey(o, msg)
		}
	}
	if m.viewport.SelectionMode() {
		return m.handleSelectionKey(msg)
	}
	if len(m.pendingImages) > 0 && m.textarea.Value() == "" {
		m.pendingImages = nil
		return m, nil
	}
	if m.running {
		m.haltPrompt = true
		return m, nil
	}

	var cmd tea.Cmd
	m.textarea, cmd = m.textarea.Update(msg)
	return m, cmd
}

// Dismisses command completion when it owns Escape.
func (m Model) handleCompletionKey() (tea.Model, tea.Cmd) {
	m.showCompletion = false
	m.complMatches = nil
	return m, nil
}

// Handles navigation while output selection is active.
func (m Model) handleSelectionKey(
	msg tea.KeyMsg,
) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "g":
		m.viewport.GotoTop()
		return m, nil
	case "G":
		m.viewport.GotoBottom()
		return m, nil
	case "j", "down":
		m.viewport.ScrollDown(1)
		return m, nil
	case "k", "up":
		m.viewport.ScrollUp(1)
		return m, nil
	case "d", "ctrl+d":
		m.viewport.ScrollHalfPageDown()
		return m, nil
	case "u", "ctrl+u":
		m.viewport.ScrollHalfPageUp()
		return m, nil
	}

	switch msg.Type {
	case tea.KeyEsc, tea.KeyEnter:
		m.viewport.SetSelectionMode(false)
		m.textarea.Focus()
		return m, nil
	case tea.KeyHome:
		m.viewport.GotoTop()
	case tea.KeyEnd:
		m.viewport.GotoBottom()
	case tea.KeyPgUp:
		m.viewport.ScrollHalfPageUp()
	case tea.KeyPgDown:
		m.viewport.ScrollHalfPageDown()
	default:
		return m, nil
	}

	return m, nil
}

// Processes keyboard input.
func (m Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	o, hasOverlay := m.keyOverlay()
	if hasOverlay {
		switch o {
		case ovHalt, ovHelp, ovPermission, ovModelSelector:
			return m.handleOverlayKey(o, msg)
		}
	}
	if updated, cmd, handled := m.handleClipboardKey(msg); handled {
		return updated, cmd
	}
	if hasOverlay {
		return m.handleOverlayKey(o, msg)
	}
	if msg.Type == tea.KeyEsc {
		return m.handleEsc(msg)
	}

	return m.handleMainKey(msg)
}

// Processes keys not owned by an active overlay.
func (m Model) handleMainKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.viewport.SelectionMode() {
		return m.handleSelectionKey(msg)
	}

	return m.handleNormalKey(msg)
}

// Handles clipboard and direct-scroll keybindings.
func (m Model) handleClipboardKey(
	msg tea.KeyMsg,
) (tea.Model, tea.Cmd, bool) {
	switch msg.String() {
	case "ctrl+c":
		var copied bool
		if m.viewport.SelectionMode() &&
			m.viewport.SelectionStart() != m.viewport.SelectionEnd() {
			lines := outputTexts(m.output)
			start, end := m.viewport.SelectionStart(),
				m.viewport.SelectionEnd()
			if start > end {
				start, end = end, start
			}
			if start < len(lines) {
				if end > len(lines) {
					end = len(lines)
				}
				raw := strings.Join(lines[start:end], "\n")
				Copy(StripANSI(raw))
				copied = true
			}
		} else if len(m.output) > 0 {
			// Copy the last agent reply when no selection is active.
			for i := len(m.output) - 1; i >= 0; i-- {
				if m.output[i].kind == "agent" {
					Copy(StripANSI(m.output[i].text))
					copied = true
					break
				}
			}
		}
		if copied {
			m.copyNotify = "✓ copied to clipboard"
			m.copyNotifyTime = time.Now()
		}
		return m, nil, true
	case "ctrl+v":
		// Paste an image first, then fall back to text.
		if data, ok := PasteImage(); ok {
			m.attachImage(data)
			return m, nil, true
		}
		pasteText := Paste()
		if pasteText != "" {
			val := m.textarea.Value()
			pos := len(val)
			m.textarea.SetValue(val + pasteText)
			m.textarea.SetCursor(pos + len(pasteText))
		}
		return m, nil, true
	case "ctrl+shift+pgdown":
		m.viewport.GotoBottom()
		return m, nil, true
	case "ctrl+shift+pgup":
		m.viewport.GotoTop()
		return m, nil, true
	}

	return m, nil, false
}

// Processes normal input and application shortcuts.
func (m Model) handleNormalKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if msg.String() == "ctrl+o" {
		cmd := m.openModelSelector(selectorModel)
		return m, cmd
	}

	switch msg.Type {
	case tea.KeyCtrlZ:
		return m, tea.Suspend

	case tea.KeyCtrlC:
		if m.cancel != nil {
			m.cancel()
		}
		return m, tea.Quit

	case tea.KeyEnter:
		command := strings.TrimSpace(m.textarea.Value())
		selectorCommand := command == "/model" || command == "/platform"
		if selectorCommand {
			m.showCompletion = false
			m.complMatches = nil
		}
		if m.running && !selectorCommand {
			return m, nil
		}
		if m.showCompletion && len(m.complMatches) > 0 {
			text := strings.TrimSpace(m.textarea.Value())
			if text == m.complMatches[m.complIdx].Name {
				m.showCompletion = false
				m.complMatches = nil
			} else {
				sel := m.complMatches[m.complIdx]
				m.textarea.SetValue(sel.Name + " ")
				m.textarea.SetCursor(len(sel.Name) + 1)
				m.showCompletion = false
				m.complMatches = nil
				return m, nil
			}
		}
		text := strings.TrimSpace(m.textarea.Value())
		if text == "" {
			return m, nil
		}
		m.textarea.Reset()
		m.inputHistory.Add(text)
		m.showCompletion = false
		m.complMatches = nil
		return m, func() tea.Msg { return submitMsg{text: text} }

	case tea.KeyRight:
		if m.textarea.Value() == "" && m.tabBar.Visible() {
			m.nextChildTab()
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd

	case tea.KeyLeft:
		if m.textarea.Value() == "" && m.tabBar.Visible() {
			m.prevChildTab()
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd

	case tea.KeyUp:
		if m.showCompletion && len(m.complMatches) > 0 {
			m.complIdx--
			if m.complIdx < 0 {
				m.complIdx = len(m.complMatches) - 1
			}
			return m, nil
		}
		if m.textarea.Value() == "" && m.tabBar.Visible() {
			m.parentTab()
			return m, nil
		}
		if (m.textarea.Value() != "" && m.inputHistory.AtNewest()) ||
			m.inputHistory.Size() == 0 {
			var cmd tea.Cmd
			m.textarea, cmd = m.textarea.Update(msg)
			return m, cmd
		}
		if entry, ok := m.inputHistory.Older(); ok {
			m.textarea.SetValue(entry)
		}
		return m, nil

	case tea.KeyDown:
		if m.showCompletion && len(m.complMatches) > 0 {
			m.complIdx++
			if m.complIdx >= len(m.complMatches) {
				m.complIdx = 0
			}
			return m, nil
		}
		// Empty input or cursor not at end → advance history.
		if m.textarea.Value() == "" || !m.inputHistory.AtNewest() {
			if entry, ok := m.inputHistory.Newer(); ok {
				if entry != "" {
					m.textarea.SetValue(entry)
				} else {
					m.textarea.Reset()
				}
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd

	case tea.KeyTab:
		if m.showCompletion && len(m.complMatches) > 0 {
			sel := m.complMatches[m.complIdx]
			m.textarea.SetValue(sel.Name + " ")
			m.textarea.SetCursor(len(sel.Name) + 1)
			m.showCompletion = false
			m.complMatches = nil
			return m, nil
		}
		// Empty input → cycle agent mode forward.
		if m.textarea.Value() == "" && !m.running {
			m.modeSwitcher.CycleForward()

			m.setMode(m.modeSwitcher.Current())
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: fmt.Sprintf(
					"Switched to %s mode.",
					m.modeSwitcher.Current(),
				),
			})
			m.syncViewport()

			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd

	case tea.KeyShiftTab:
		// Shift+Tab → cycle agent mode reverse.
		if m.textarea.Value() == "" && !m.running {
			m.modeSwitcher.CycleReverse()

			m.setMode(m.modeSwitcher.Current())
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: fmt.Sprintf(
					"Switched to %s mode.",
					m.modeSwitcher.Current(),
				),
			})
			m.syncViewport()

			return m, nil
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		return m, cmd

	case tea.KeyCtrlP:
		// Command palette toggle.
		m.commandPalette.Toggle()
		return m, nil

	case tea.KeyCtrlL:
		// Toggle log section visibility.
		m.logExpanded = !m.logExpanded
		m.syncViewport()
		return m, nil

	case tea.KeyCtrlT:
		// Toggle thinking block visibility.
		m.thinkingExpanded = !m.thinkingExpanded
		m.syncViewport()
		return m, nil

	case tea.KeyCtrlH:
		// Toggle help overlay.
		if m.showHelp != nil {
			m.showHelp.Toggle()
		}
		return m, nil

	case tea.KeyCtrlR:
		// Reverse-i-search toggle.
		m.reverseSearch.Toggle()
		return m, nil

	case tea.KeyCtrlS:
		// Reverse-i-search backward cycle when active.
		if m.reverseSearch.Visible() {
			m.reverseSearch.CycleReverse()
			return m, nil
		}
		return m, nil

	case tea.KeyPgUp:
		n := 1
		if m.scrollAccel != nil && m.scrollAccel.Enabled() {
			n = int(m.scrollAccel.Tick())
		}
		for i := 0; i < n; i++ {
			m.viewport.ScrollHalfPageUp()
		}
		return m, nil

	case tea.KeyPgDown:
		n := 1
		if m.scrollAccel != nil && m.scrollAccel.Enabled() {
			n = int(m.scrollAccel.Tick())
		}
		for i := 0; i < n; i++ {
			m.viewport.ScrollHalfPageDown()
		}
		return m, nil

	case tea.KeyRunes:
		// @-reference trigger: detect @ at cursor position.
		if len(msg.Runes) == 1 && msg.Runes[0] == '@' {
			var cmd tea.Cmd
			m.textarea, cmd = m.textarea.Update(msg)
			m.updateCompletion()
			return m, cmd
		}
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		m.updateCompletion()
		return m, cmd

	default:
		// Delegate to textarea, then check for completion trigger.
		var cmd tea.Cmd
		m.textarea, cmd = m.textarea.Update(msg)
		m.updateCompletion()
		return m, cmd
	}
}

// Publishes a successful platform change and refreshes model metadata.
func (m *Model) finishPlatformSwitch(message string) tea.Cmd {
	if newProv := m.configOverrider.Provider(); newProv != nil {
		m.provider = newProv
	}
	m.refreshConfigCompletions()
	m.modelInfo = llm.ModelInfo{}
	llm.InvalidateModelInfo(m.model)
	m.output = append(m.output, outputEntry{
		kind: "agent", text: message,
	})
	m.syncViewport()
	return m.fetchModelInfo()
}

func (m *Model) refreshConfigCompletions() {
	if m.configOverrider != nil {
		m.complEngine.SetConfigValues(m.configOverrider.Config())
	}
}

// Checks the current input and updates completion state.
func (m *Model) updateCompletion() {
	val := m.textarea.Value()
	if strings.HasPrefix(val, "/") {
		matches := m.complEngine.Complete(val)
		if len(matches) > 0 {
			m.complMatches = matches
			m.complIdx = 0
			m.showCompletion = true
			return
		}
	}
	// @-reference completion.
	if idx := strings.LastIndex(val, "@"); idx >= 0 {
		query := val[idx+1:]
		if idx == 0 || val[idx-1] == ' ' {
			items := m.referenceEngine.Complete(query)
			if len(items) > 0 {
				m.complMatches = nil
				for _, item := range items {
					m.complMatches = append(m.complMatches, CompletionCommand{
						Name:        item.Label,
						Description: item.Kind,
					})
				}
				m.complIdx = 0
				m.showCompletion = true
				return
			}
		}
	}
	m.showCompletion = false
	m.complMatches = nil
}

// Processes a user message by running the agent turn. !-prefixed
// shell commands run outside the agent loop.
func (m Model) handleSubmit(text string) (tea.Model, tea.Cmd) {
	if handled, out, err := m.shellCmdHandler.Handle(text); handled {
		m.output = append(m.output, outputEntry{
			kind: "user",
			text: text,
		})
		if err != nil {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: err.Error(),
			})
		} else {
			result := FormatOutput(out)
			if result != "" {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: result,
				})
			}
		}
		m.syncViewport()
		return m, nil
	}

	// Resolve @-references in the message before sending to agent.
	text, refContent := m.resolveReferences(text)

	m.output = append(m.output, outputEntry{
		kind: "user",
		text: text,
	})
	m.syncViewport()

	if cmd, done, err := m.handleCommand(text); done {
		return m, tea.Quit
	} else if err != nil {
		return m, func() tea.Msg {
			return outputMsg{text: fmt.Sprintf("Error: %v", err)}
		}
	} else if cmd {
		screenCmd := m.screenCmd
		m.screenCmd = nil

		return m, screenCmd
	}

	// Clear completed subagent tabs from previous turn before
	// starting a new one.
	m.clearSubagentTabs()

	var images []llm.ImageData
	if len(m.pendingImages) > 0 {
		if !m.visionSupported() {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: fmt.Sprintf(
					"model %q does not support image input — "+
						"switch with /model <name>",
					m.model,
				),
			})
			m.syncViewport()

			return m, nil
		}
		images = m.pendingImageData()
		chip := pendingChipText(m.pendingImages...)
		m.pendingImages = nil
		m.output = append(m.output, outputEntry{
			kind: "image",
			text: chip,
		})
		m.syncViewport()
	}

	if refContent != "" {
		text = refContent + "\n\n" + text
	}

	m.running = true
	m.startTime = time.Now()
	m.tokensDown = 0
	m.streamBuf = NewStreamBuffer()
	m.spinner.Start("thinking…")

	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	if id, err := util.NewUUID(); err == nil {
		ctx = agent.WithInputID(ctx, id)
		m.activeInputID = id
	} else {
		slog.Warn("generate input id failed", "err", err)
	}
	if m.executions != nil {
		ctx = execution.WithManager(ctx, m.executions)
	}

	return m, tea.Batch(
		m.runAgentTurn(ctx, text, images),
		func() tea.Msg { return spinnerTickMsg{} },
		tea.HideCursor,
	)
}

// Validates and stages a clipboard image for the next message.
// Oversized images are rejected with an inline error.
func (m *Model) attachImage(data []byte) {
	if len(data) > maxImageBytes {
		m.output = append(m.output, outputEntry{
			kind: "error",
			text: fmt.Sprintf(
				"image too large (%s > %s limit)",
				humanBytes(len(data)), humanBytes(maxImageBytes),
			),
		})
		m.syncViewport()

		return
	}
	media, _ := util.SniffImageType(data)
	w, h := imageDims(data)
	m.pendingImages = append(m.pendingImages, pendingImage{
		data:   llm.ImageData{MediaType: media, Data: data},
		width:  w,
		height: h,
	})

}

// Reports whether the active model accepts image input. Model info
// is re-resolved (cache-backed) so late config overrides and the
// vision heuristic apply even when startup fetch fell back.
func (m Model) visionSupported() bool {
	if m.provider != nil && m.configOverrider != nil {
		if fetcher, ok := m.provider.(llm.ModelInfoFetcher); ok {
			info, _ := llm.FetchModelInfo(
				context.Background(),
				fetcher, m.model, m.configOverrider.Config(),
			)

			return info.SupportsVision
		}
	}

	return m.modelInfo.SupportsVision
}

// Converts pending attachments to provider image data.
func (m Model) pendingImageData() []llm.ImageData {
	images := make([]llm.ImageData, 0, len(m.pendingImages))
	for _, p := range m.pendingImages {
		images = append(images, p.data)
	}

	return images
}

// Renders the attachment summary shown above the input while images
// are staged.
func pendingChipText(images ...pendingImage) string {
	if len(images) == 1 {
		p := images[0]
		media := strings.TrimPrefix(p.data.MediaType, "image/")
		return fmt.Sprintf(
			"[📎 image %dx%d %s %s — ⚠ sent to provider (esc removes)]",
			p.width, p.height, strings.ToUpper(media),
			humanBytes(len(p.data.Data)),
		)
	}

	return fmt.Sprintf(
		"[📎 %d images — ⚠ sent to provider (esc removes)]",
		len(images),
	)
}

// Reads pixel dimensions from PNG/JPEG headers; 0s when the header
// cannot be parsed.
func imageDims(data []byte) (int, int) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0
	}

	return cfg.Width, cfg.Height
}

// Formats a byte count for display, e.g. 421888 → "412.0 KiB".
func humanBytes(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KiB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// Renders the pending attachment chip line above the input.
func (m Model) renderPendingChip() string {
	width := m.width - 2
	if width < 1 {
		width = 1
	}
	line := pendingChipText(m.pendingImages...)
	if lipgloss.Width(line) > width {
		line = lipgloss.NewStyle().MaxWidth(width).Render(line)
	}

	return m.theme.StatusKey.Render(line)
}

// Prints executions from the session database. An optional status or
// "all" argument filters the query.
func (m *Model) handleExecutionsCommand(parts []string) {
	if m.executions == nil {
		m.output = append(m.output, outputEntry{
			kind: "error",
			text: "execution tracking is disabled",
		})
		m.syncViewport()

		return
	}

	filter := execution.Filter{Limit: 20}
	if m.session != nil {
		filter.SessionID = m.session.ID()
	}

	for _, arg := range parts[1:] {
		if arg == "all" {
			filter.SessionID = ""

			continue
		}
		status, ok := execution.ParseStatus(arg)
		if !ok {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: "usage: /executions [all|status]",
			})
			m.syncViewport()

			return
		}
		filter.Statuses = []execution.Status{status}
	}

	rows, err := m.executions.List(context.Background(), filter)
	if err != nil {
		m.output = append(m.output, outputEntry{
			kind: "error",
			text: "executions: " + err.Error(),
		})
		m.syncViewport()

		return
	}

	if len(rows) == 0 {
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: "No executions found.",
		})
		m.syncViewport()

		return
	}

	var b strings.Builder
	b.WriteString("executions (sessions.db):\n")
	for _, r := range rows {
		age := time.Since(r.CreatedAt).Round(time.Second)
		fmt.Fprintf(&b, "  %s  %-16s %-10s %-8s %s\n",
			r.ID, r.Status, r.Tool, age, r.Command)
		if r.Error != "" {
			fmt.Fprintf(&b, "    %s\n", r.Error)
		}
	}

	m.output = append(m.output, outputEntry{
		kind: "agent",
		text: b.String(),
	})
	m.syncViewport()
}

// Processes slash commands. Returns (handled, shouldQuit, error).
func (m *Model) handleCommand(line string) (bool, bool, error) {
	if !strings.HasPrefix(line, "/") {
		return false, false, nil
	}

	parts := strings.Fields(line)
	if len(parts) == 0 {
		return false, false, nil
	}

	switch parts[0] {
	case "/quit":
		return true, true, nil

	case "/reset":
		m.session.Reset()
		m.output = m.output[:0]
		m.invalidateRenderCache()
		m.syncViewport()
		return true, false, nil

	case "/model":
		if len(parts) >= 2 {
			if m.configOverrider == nil {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: "Config override not available.",
				})
				m.syncViewport()
				return true, false, nil
			}
			msg, err := m.configOverrider.Set("model", parts[1])
			if err != nil {
				m.output = append(m.output, outputEntry{
					kind: "error",
					text: fmt.Sprintf("error: %v", err),
				})
				m.syncViewport()
				return true, false, nil
			}
			m.model = parts[1]
			m.refreshConfigCompletions()
			m.modelInfo = llm.ModelInfo{}
			llm.InvalidateModelInfo(parts[1])
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: msg,
			})
			m.syncViewport()
			m.screenCmd = m.fetchModelInfo()
			return true, false, nil
		}
		m.screenCmd = m.openModelSelector(selectorModel)
		return true, false, nil

	case "/platform":
		if len(parts) >= 2 {
			if m.configOverrider == nil {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: "Config override not available.",
				})
				m.syncViewport()
				return true, false, nil
			}
			if parts[1] == llm.OpenCodeGoPlatform ||
				parts[1] == "opencode_zen" {
				cfg := m.configOverrider.Config()
				model := m.model
				if model == "" {
					model = cfg.Model
				}
				if model == "" {
					m.output = append(m.output, outputEntry{
						kind: "error", text: "model is required",
					})
					m.syncViewport()
					return true, false, nil
				}
				model = selectorModelForPlatform(parts[1], model)
				msg, err := m.configOverrider.SetMany(
					[]string{"provider", "model"},
					[]string{"opencode_zen", model},
					agent.SetOptions{},
				)
				if errors.Is(err, agent.ErrModelSelectionUnchanged) {
					m.output = append(m.output, outputEntry{
						kind: "agent",
						text: fmt.Sprintf(
							"platform %q already selected", parts[1],
						),
					})
					m.syncViewport()
					return true, false, nil
				}
				if err != nil {
					m.output = append(m.output, outputEntry{
						kind: "error",
						text: fmt.Sprintf("error: %v", err),
					})
					m.syncViewport()
					return true, false, nil
				}
				m.model = model
				m.screenCmd = m.finishPlatformSwitch(msg)
				return true, false, nil
			}
			msg, err := m.configOverrider.Set(
				"provider", parts[1],
			)
			if err != nil {
				m.output = append(m.output, outputEntry{
					kind: "error",
					text: fmt.Sprintf("error: %v", err),
				})
				m.syncViewport()
				return true, false, nil
			}
			m.screenCmd = m.finishPlatformSwitch(msg)
			return true, false, nil
		}
		m.screenCmd = m.openModelSelector(selectorPlatform)
		return true, false, nil

	case "/apikey":
		if len(parts) >= 2 {
			if m.configOverrider == nil {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: "Config override not available.",
				})
				m.syncViewport()
				return true, false, nil
			}
			value := strings.Join(parts[1:], " ")
			msg, err := m.configOverrider.Set(
				"apikey", value,
			)
			if err != nil {
				m.output = append(m.output, outputEntry{
					kind: "error",
					text: fmt.Sprintf("error: %v", err),
				})
				m.syncViewport()
				return true, false, nil
			}
			if newProv := m.configOverrider.Provider(); newProv != nil {
				m.provider = newProv
			}
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: msg,
			})
			m.syncViewport()
			return true, false, nil
		}
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: "apikey is set (use /apikey <key> to change)",
		})
		m.syncViewport()
		return true, false, nil

	case "/agent":
		if len(parts) == 2 {
			if m.setMode(parts[1]) {
				m.output = append(m.output, outputEntry{
					kind: "agent",
					text: fmt.Sprintf("Switched to %s mode.", m.mode),
				})
				m.syncViewport()

				return true, false, nil
			}

			return true, false, fmt.Errorf("unknown agent mode: %s", parts[1])
		}
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: m.mode,
		})
		m.syncViewport()
		return true, false, nil

	case "/scope":
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("scope: %d bytes", m.scopeInfo.TotalBytes))
		if m.scopeInfo.PrimaryPath != "" {
			sb.WriteString(fmt.Sprintf("\n  primary: %s", m.scopeInfo.PrimaryPath))
		}
		for _, inst := range m.scopeInfo.Instructions {
			sb.WriteString(fmt.Sprintf("\n  instruction: %s", inst))
		}
		text := sb.String()
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: text,
		})
		m.syncViewport()
		return true, false, nil

	case "/tui":
		m.applyFullscreen(!m.fullscreen)
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: fmt.Sprintf("Fullscreen: %v", m.fullscreen),
		})
		m.syncViewport()
		return true, false, nil

	case "/memory":
		m.handleMemoryCommand(parts)
		return true, false, nil

	case "/context":
		args := strings.TrimPrefix(line, "/context")
		args = strings.TrimSpace(args)
		m.handleContextCommand(args)
		return true, false, nil

	case "/cancel":
		if len(parts) < 2 {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: "usage: /cancel <execution-id>",
			})
			m.syncViewport()

			return true, false, nil
		}
		if m.executions == nil {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: "execution tracking is disabled",
			})
			m.syncViewport()

			return true, false, nil
		}
		if err := m.executions.Cancel(parts[1]); err != nil {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: "cancel: " + err.Error(),
			})
		} else {
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: "Cancelled execution " + parts[1] + ".",
			})
		}
		m.syncViewport()

		return true, false, nil

	case "/executions":
		m.handleExecutionsCommand(parts)
		return true, false, nil

	case "/help":
		if m.showHelp != nil {
			m.showHelp.Show()
		}
		return true, false, nil

	case "/log":
		if len(parts) == 2 {
			var lvl slog.Level
			switch parts[1] {
			case "debug":
				lvl = slog.LevelDebug
			case "info":
				lvl = slog.LevelInfo
			case "warn":
				lvl = slog.LevelWarn
			case "error":
				lvl = slog.LevelError
			default:
				return true, false, fmt.Errorf(
					"unknown log level: %s (want debug|info|warn|error)",
					parts[1],
				)
			}
			m.logLevel = lvl
			if m.logHandler != nil {
				m.logHandler.SetLevel(lvl)
			}
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: fmt.Sprintf("Log level: %s", lvl),
			})
			m.syncViewport()
			return true, false, nil
		}
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: fmt.Sprintf("Log level: %s", m.logLevel),
		})
		m.syncViewport()
		return true, false, nil

	case "/config":
		if len(parts) > 1 &&
			(parts[1] != "path" || len(parts) > 4) {
			return true, false, fmt.Errorf("usage: /config path [--file <path>]")
		}
		file := ""
		optionStart := 1
		if len(parts) > 1 {
			optionStart = 2
		}
		if len(parts) > optionStart {
			if len(parts) != optionStart+2 ||
				parts[optionStart] != "--file" {
				return true, false, fmt.Errorf("invalid /config path options")
			}
			file = parts[optionStart+1]
		}
		if m.configOverrider == nil {
			m.output = append(m.output, outputEntry{
				kind: "agent", text: "Config override not available.",
			})
			m.syncViewport()
			return true, false, nil
		}
		path, err := m.configOverrider.ConfigPath(file)
		if err != nil {
			return true, false, err
		}
		m.output = append(m.output, outputEntry{
			kind: "agent", text: path,
		})
		m.syncViewport()
		return true, false, nil

	case "/unset":
		options := agent.SetOptions{}
		arg := 1
		for arg < len(parts) && strings.HasPrefix(parts[arg], "--") {
			switch parts[arg] {
			case "--session":
				options.SessionOnly = true
			case "--force":
				options.Force = true
			case "--file":
				arg++
				if arg >= len(parts) {
					return true, false, fmt.Errorf("/unset --file requires a path")
				}
				options.File = parts[arg]
			default:
				return true, false, fmt.Errorf("unknown /unset option %q", parts[arg])
			}
			arg++
		}
		if len(parts)-arg != 1 {
			m.output = append(m.output, outputEntry{
				kind: "agent", text: "usage: /unset [options] <path>",
			})
			m.syncViewport()
			return true, false, nil
		}
		if m.configOverrider == nil {
			m.output = append(m.output, outputEntry{
				kind: "agent", text: "Config override not available.",
			})
			m.syncViewport()
			return true, false, nil
		}
		msg, err := m.configOverrider.UnsetWithOptions(parts[arg], options)
		if err != nil {
			m.output = append(m.output, outputEntry{
				kind: "error", text: fmt.Sprintf("error: %v", err),
			})
		} else {
			m.refreshConfigCompletions()
			m.output = append(m.output, outputEntry{
				kind: "agent", text: fmt.Sprintf("⚙ %s", msg),
			})
		}
		m.syncViewport()
		return true, false, nil

	case "/set":
		options := agent.SetOptions{}
		arg := 1
		for arg < len(parts) && strings.HasPrefix(parts[arg], "--") {
			switch parts[arg] {
			case "--session":
				options.SessionOnly = true
			case "--save":
				options.SaveSecret = true
			case "--yaml":
				options.YAML = true
			case "--string":
				options.String = true
			case "--force":
				options.Force = true
			case "--file":
				arg++
				if arg >= len(parts) {
					return true, false, fmt.Errorf("/set --file requires a path")
				}
				options.File = parts[arg]
			default:
				return true, false, fmt.Errorf("unknown /set option %q", parts[arg])
			}
			arg++
		}
		if len(parts)-arg < 2 {
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: "usage: /set [options] <path> <value>",
			})
			m.syncViewport()
			return true, false, nil
		}
		param := parts[arg]
		value := strings.Join(parts[arg+1:], " ")
		if m.configOverrider == nil {
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: "Config override not available.",
			})
			m.syncViewport()
			return true, false, nil
		}
		msg, err := m.configOverrider.SetWithOptions(param, value, options)
		if err != nil {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: fmt.Sprintf("error: %v", err),
			})
		} else {
			m.refreshConfigCompletions()
			m.output = append(m.output, outputEntry{
				kind: "agent",
				text: fmt.Sprintf("⚙ %s", msg),
			})
			if param == "tui.fullscreen" {
				m.applyFullscreen(
					m.configOverrider.Config().TUI.Fullscreen,
				)
			}
		}
		m.syncViewport()

		return true, false, nil

	default:
		return true, false, fmt.Errorf("unknown command: %s", parts[0])
	}
}

// Submits an input through the shared backend.
func (m Model) runAgentTurn(
	ctx context.Context, input string, images []llm.ImageData,
) tea.Cmd {
	return func() tea.Msg {
		if m.backend == nil || m.session == nil {
			return errorMsg{err: errors.New("backend unavailable")}
		}
		if m.orchestrator != nil && m.toolRules != nil {
			m.orchestrator.PermFunc = m.toolPermissionFunc
		}
		_, err := m.backend.SubmitInput(ctx, m.session.ID(), backend.Input{
			ID:        backend.InputID(agent.InputIDFrom(ctx)),
			Text:      input,
			Images:    images,
			ModelInfo: m.modelInfo,
			// Keep the existing non-streaming TUI turn behavior.
			Stream:            false,
			Mode:              m.mode,
			Model:             m.model,
			Override:          m.override,
			PermissionHandler: m.backendPermissionHandler(),
			SecretHandler:     m.backendSecretHandler(),
		})
		if err != nil {
			return errorMsg{err: err}
		}

		return nil
	}
}

func (m Model) backendPermissionHandler() backend.PermissionHandler {
	if m.toolRules == nil {
		return nil
	}

	return agent.AdaptPermissionHandler(m.toolPermissionFunc)
}

// Reads SSE events and converts them to tea.Msg values.
// It tracks whether reasoning deltas have been seen so that when a text
// delta arrives, the thinking block is finalized first.
func (m Model) consumeStream(
	events <-chan llm.StreamEvent,
) tea.Cmd {
	wasReasoning := false
	pendingText := ""
	return func() tea.Msg {
		// Return buffered text delta from a previous call.
		if pendingText != "" {
			d := pendingText
			pendingText = ""
			return streamDeltaMsg{delta: d}
		}
		for ev := range events {
			switch {
			case ev.Done:
				return streamDoneMsg{}
			case ev.Type == "reasoning" && ev.Delta != "":
				wasReasoning = true
				return thinkingDeltaMsg{delta: ev.Delta}
			case ev.Type == "text" && ev.Delta != "":
				if wasReasoning {
					wasReasoning = false
					pendingText = ev.Delta
					return thinkingEndMsg{}
				}
				return streamDeltaMsg{delta: ev.Delta}
			case ev.Type == "error":
				return errorMsg{
					err: fmt.Errorf("stream: %s", ev.Delta),
				}
			}
		}
		return streamDoneMsg{}
	}
}

// Implements agent.ToolPermissionFunc for the TUI.
func (m *Model) toolPermissionFunc(
	request agent.ToolPermissionRequest,
) agent.ToolPermissionResponse {
	service := m.approvals
	if service == nil {
		service = approval.NewService(nil, 0)
	}
	result := service.Request(
		request.Context,
		session.ApprovalRecord{
			SessionID:       request.SessionID,
			ExecutionID:     request.ExecutionID,
			Tool:            request.Tool,
			CommandRedacted: request.CommandRedacted,
			RulePattern:     request.RulePattern,
			RuleAction:      request.RuleAction,
			Reason:          request.Reason,
		},
		func(record session.ApprovalRecord) approval.Prompt {
			prompt := NewPermissionPrompt(
				request.Tool, request.Command, request.Reason,
				request.RulePattern,
			)
			prompt.ApprovalID = record.ID
			m.permissionReqChan <- prompt

			return approval.Prompt{
				Decisions: prompt.Choice,
				OnExpire: func() {
					select {
					case m.permissionExpireChan <- record.ID:
					default:
					}
				},
				OnDecision: func(approval.Decision) {
					select {
					case m.permissionExpireChan <- record.ID:
					default:
					}
				},
			}
		},
	)
	if request.Resolution != nil {
		request.Resolution.ApprovalID = result.ApprovalID
		request.Resolution.DecidedBy = result.DecidedBy
		request.Resolution.DecisionSource = result.DecisionSource
		request.Resolution.Scope = result.Scope
	}

	switch result.Decision {
	case approval.DecisionAlways:
		return agent.PermAllowAll
	case approval.DecisionOnce:
		return agent.PermAllow
	default:
		return agent.PermDeny
	}
}

// Returns the system prompt for streaming requests.
func (m Model) buildSystemPrompt() string {
	if m.override != "" {
		return m.override
	}
	return fmt.Sprintf(
		"You are in %s mode. %s",
		m.mode, m.scope,
	)
}

// Renders the final accumulated content when streaming ends.
func (m Model) finalizeStream() (tea.Model, tea.Cmd) {
	// End any active thinking block.
	if m.thinking.Active() {
		m.thinking.End()
	}

	remaining := m.streamBuf.Flush()
	if remaining != "" {
		text := remaining
		if m.glamourEnabled {
			text = RenderMarkdown(remaining, m.width-2)
		}
		m.output = append(m.output, outputEntry{
			kind: "agent",
			text: text,
		})
	}
	m.tokensDown = m.streamBuf.Tokens()
	m.running = false
	m.currentTool = ""
	m.currentToolStatus = ""
	m.textarea.Reset()
	m.updateCtxStats()
	m.syncViewport()
	// Delay spinner stop so user sees output first.
	return m, tea.Batch(
		tea.Tick(
			200*time.Millisecond,
			func(_ time.Time) tea.Msg {
				return spinnerStopMsg{}
			},
		),
	)
}

// Processes the settle timer expiry and finalizes the stream.
func (m Model) handleSettle() (tea.Model, tea.Cmd) {
	m.settleTimer = nil
	return m.finalizeStream()
}

// Updates the viewport with current output.
func (m *Model) syncViewport() {
	m.ensureLayout()
	vpWidth := m.viewport.Width()
	if vpWidth < 1 {
		vpWidth = 1
	}
	if len(m.rendered) > len(m.output) {
		m.rendered = m.rendered[:len(m.output)]
	}
	for len(m.rendered) < len(m.output) {
		m.rendered = append(m.rendered, renderedEntry{})
	}

	var sb strings.Builder
	sb.Grow(len(m.vpContent))
	spans := make([]LineSpan, 0, len(m.output))
	line := 0
	m.rendersThisFrame = 0
	// Entries moved to the scrollback already are no longer framed.
	committing := m.commitsScrollback()
	for i, entry := range m.output {
		if committing && entry.printed {
			continue
		}
		selected := m.viewport.SelectionMode() &&
			i >= m.viewport.SelectionStart() &&
			i < m.viewport.SelectionEnd()
		cached := &m.rendered[i]
		var rendered string
		if cached.width == vpWidth && cached.sel == selected {
			rendered = cached.text
		} else {
			rendered = m.renderEntry(entry, vpWidth, selected)
			*cached = renderedEntry{
				text:  rendered,
				width: vpWidth,
				sel:   selected,
			}
			m.rendersThisFrame++
		}
		spans = append(spans, LineSpan{
			Entry:     i,
			StartLine: line,
			EndLine:   line + strings.Count(rendered, "\n"),
		})
		line = spans[len(spans)-1].EndLine + 1
		sb.WriteString(rendered)
		sb.WriteString("\n")
	}
	m.viewport.SetLineSpans(spans)

	// Thinking block (collapsible, above log section).
	if len(m.thinking.Lines()) > 0 || m.thinking.Active() {
		if m.thinkingExpanded {
			sb.WriteString(m.renderThinkingBlock())
		} else {
			sb.WriteString(m.renderThinkingPreview())
		}
	}

	// Log section (collapsible, at bottom of output).
	if len(m.logEntries) > 0 && m.logExpanded {
		sb.WriteString(m.renderLogSection())
	}

	content := sb.String()
	m.vpLines = 0
	if content != "" {
		m.vpLines = strings.Count(content, "\n") + 1
	}
	if !m.vpDirty && content == m.vpContent {
		if m.viewport.FollowMode() {
			m.viewport.GotoBottom()
		}
		return
	}
	m.vpContent = content
	m.vpDirty = false
	m.viewport.SetContent(content)
	m.viewport.NotifyContentAdded()
}

// Reports whether entries that leave the viewport are written to the
// terminal's native scrollback. The alternate screen has no scrollback,
// and subagent tabs swap the transcript wholesale, so neither commits.
func (m Model) commitsScrollback() bool {
	return !m.fullscreen && !m.tabBar.Visible()
}

// Prints the entries that scrolled out of the viewport to the terminal
// above the live frame, so multiplexer copy mode, wheel scroll and the
// outer terminal can reach the transcript. Returns nil when nothing
// moved.
func (m *Model) commitFinished() tea.Cmd {
	if m.holdCommit || !m.commitsScrollback() {
		return nil
	}
	// Printing above the frame only keeps the scroll math intact while
	// the transcript frame is exactly one screen tall, so skip when the
	// size is unknown, the viewport is collapsed, or an overlay or the
	// help screen has replaced or shrunk the frame.
	if m.height <= 0 || m.viewport.Height() < 1 {
		return nil
	}
	if m.overlayActive(ovHelp) || m.overlayHeight() > 0 {
		return nil
	}
	if m.viewport.SelectionMode() || !m.viewport.FollowMode() {
		return nil
	}

	// Entries fully above the bottom-anchored window are off screen; a
	// partially visible entry stays framed so no gap opens up.
	start := m.vpLines - m.viewport.Height()
	if start <= 0 {
		return nil
	}

	var lines []string
	vpWidth := m.viewport.Width()
	if vpWidth < 1 {
		vpWidth = 1
	}
	for _, span := range m.viewport.spans {
		if span.EndLine >= start {
			break
		}
		entry := &m.output[span.Entry]
		if entry.printed {
			continue
		}
		cached := m.rendered[span.Entry]
		// Selection exit does not re-sync, so a highlighted render may
		// still be cached here; never print that styling.
		if cached.width == vpWidth && !cached.sel {
			lines = append(lines, cached.text)
		} else {
			lines = append(lines, m.renderEntry(*entry, vpWidth, false))
		}
		entry.printed = true
	}
	if len(lines) == 0 {
		return nil
	}

	m.syncViewport()
	return tea.Println(strings.Join(lines, "\n"))
}

// Switches between the inline frame and the alternate screen. The alt
// screen has no scrollback, so leaving it resumes committing, and the
// pending commit waits until the screen is actually restored.
func (m *Model) applyFullscreen(fullscreen bool) {
	if m.fullscreen == fullscreen {
		return
	}
	m.fullscreen = fullscreen
	if fullscreen {
		m.screenCmd = tea.EnterAltScreen

		return
	}
	m.holdCommit = true
	m.screenCmd = tea.Sequence(
		tea.ExitAltScreen,
		func() tea.Msg { return screenSettledMsg{} },
	)
}

// Renders one output entry at the given width, applying selection.
func (m *Model) renderEntry(
	entry outputEntry,
	width int,
	selected bool,
) string {
	// Strip incomplete ANSI sequences before styling.
	text := StripPartialANSI(entry.text)
	var rendered string
	switch entry.kind {
	case "user":
		rendered = m.theme.UserInput.Width(width).Render("❯ " + text)
	case "agent":
		rendered = m.theme.AgentReply.Width(width).Render(text)
	case "tool":
		rendered = m.theme.ToolRunning.Width(width).Render("⟳ " + text)
	case "error":
		rendered = m.theme.Error.Width(width).Render("✗ " + text)
	case "memory":
		rendered = m.theme.StatusKey.Width(width).Render("  " + text)
	case "image":
		rendered = m.theme.StatusKey.Width(width).Render("  " + text)
	}
	if selected {
		rendered = m.theme.Selection.Render(rendered)
	}

	return rendered
}

// Discards cached renders after the output slice is replaced wholesale.
func (m *Model) invalidateRenderCache() {
	m.rendered = m.rendered[:0]
	m.vpContent = ""
	m.vpDirty = true
}

// Calculates the total height of non-viewport fixed chrome.
func (m Model) fixedHeight() int {
	inputHeight := m.inputLineHeight()
	// upper separator + lower separator + status bar.
	statusHeight := 3

	// Pending image chip line above the input.
	if len(m.pendingImages) > 0 {
		statusHeight++
	}

	if m.tabBar.Visible() {
		statusHeight++
	}

	// New content indicator pushes status bar down by 1.
	if !m.viewport.FollowMode() && m.viewport.NewContent() {
		statusHeight++
	}

	return inputHeight + statusHeight
}

// Calculates available item row count for an overlay given its chrome rows.
func (m Model) itemBudget(headerRows, footerRows int) int {
	budget := m.height - m.fixedHeight() - headerRows - footerRows - 1
	if budget < 1 {
		budget = 1
	}

	return budget
}

// Recalculates viewport height from cached dimensions.
func (m *Model) ensureLayout() {
	if m.height <= 0 {
		return
	}
	m.ensureLayoutWithOverlayHeight(m.overlayHeight())
}

// Sets the viewport height using the rendered overlay rows.
func (m *Model) ensureLayoutWithOverlayHeight(overlayHeight int) {
	if m.height <= 0 {
		return
	}

	vpHeight := m.height - m.fixedHeight() - overlayHeight
	if vpHeight < 0 {
		vpHeight = 0
	}

	m.viewport.SetHeight(vpHeight)
}

// Renders active overlays in their priority order.
func (m Model) overlayViews() []string {
	var views []string
	for _, o := range overlayOrder {
		if o == ovHelp || !m.overlayActive(o) {
			continue
		}
		if view := m.overlayView(o); view != "" {
			views = append(views, view)
		}
	}

	return views
}

// Renders one overlay.
func (m Model) overlayView(o overlay) string {
	switch o {
	case ovHalt:
		return strings.TrimSuffix(m.renderHaltPrompt(m.width), "\n")
	case ovPermission:
		return strings.TrimSuffix(
			m.renderPermissionPrompt(m.width), "\n",
		)
	case ovSecret:
		return strings.TrimSuffix(m.renderSecretPrompt(m.width), "\n")
	case ovPalette:
		return strings.TrimSuffix(m.renderPaletteWithFilter(), "\n")
	case ovModelSelector:
		return strings.TrimSuffix(m.renderModelSelector(), "\n")
	case ovSearch:
		return strings.TrimSuffix(m.renderReverseSearch(), "\n")
	case ovCompletion:
		return strings.TrimSuffix(m.renderCompletionPopup(), "\n")
	}

	return ""
}

// Calculates height from the same overlay strings that View renders.
func overlayViewsHeight(views []string) int {
	height := 0
	for _, view := range views {
		height += lipgloss.Height(view)
	}

	return height
}

// Calculates total height of active overlay popups.
func (m Model) overlayHeight() int {
	return overlayViewsHeight(m.overlayViews())
}

// Returns the number of visual lines the input prompt occupies.
func (m Model) inputLineHeight() int {
	inputText := StripPartialANSI(m.textarea.Value())
	avail := m.width - 2
	if avail < 1 {
		avail = 1
	}
	wrapped := wrapText(inputText, avail)
	lines := strings.Count(wrapped, "\n") + 1
	if lines < 1 {
		lines = 1
	}
	return lines
}

// Returns the visual line and column of the cursor
// in the word-wrapped output for the given wrapped lines and original text.
func (m Model) cursorVisualPos(
	lines []string, text string, width int,
) (int, int) {
	cursorLine := m.textarea.Line()
	li := m.textarea.LineInfo()
	colRunes := li.ColumnOffset + li.StartColumn

	textLines := strings.Split(text, "\n")
	bytePos := 0
	for i := 0; i < cursorLine && i < len(textLines); i++ {
		bytePos += len(textLines[i]) + 1
	}
	if cursorLine < len(textLines) {
		runes := []rune(textLines[cursorLine])
		if colRunes > len(runes) {
			colRunes = len(runes)
		}
		bytePos += len(string(runes[:colRunes]))
	}
	if bytePos > len(text) {
		bytePos = len(text)
	}

	origPos := 0
	for li, line := range lines {
		lineLen := len(line)
		if origPos+lineLen > bytePos {
			return li, bytePos - origPos
		}
		if origPos+lineLen == bytePos {
			return li, lineLen
		}
		origPos += lineLen
		if origPos < len(text) {
			if text[origPos] == '\n' {
				origPos++
			} else if text[origPos] == ' ' &&
				origPos+1 < len(text) &&
				text[origPos+1] != '\n' {
				origPos++
			}
		}
	}
	return len(lines) - 1, len([]rune(lines[len(lines)-1]))
}

// Returns the number of body lines the help overlay
// currently renders (excluding the fixed title and footer rows), so the
// scroll clamp can use the real content size.
func (m Model) helpContentHeight() int {
	var params []agent.ParamInfo
	if m.configOverrider != nil {
		params = m.configOverrider.OverrideableParams()
	}
	return helpLineCount(helpContent(m.mode, params))
}

// Renders the entire UI.
func (m Model) View() string {
	// Help replaces the frame instead of stacking with inline overlays.
	if m.showHelp != nil && m.showHelp.Visible() {
		m.ensureLayout()
		return m.renderHelpOverlay()
	}

	overlays := m.overlayViews()
	m.ensureLayoutWithOverlayHeight(overlayViewsHeight(overlays))
	var sections []string

	// Output pane (top, scrollable).
	if m.viewport.Height() > 0 {
		sections = append(sections, m.viewport.View())
	}

	// New content indicator when follow mode paused.
	if !m.viewport.FollowMode() && m.viewport.NewContent() {
		sections = append(sections,
			m.theme.Spinner.Render("↓ new content"),
		)
	}

	for _, overlay := range overlays {
		sections = append(sections, overlay)
	}

	// Upper separator.
	sections = append(sections, m.renderSeparator(""))

	// Pending image chip above the input.
	if len(m.pendingImages) > 0 {
		sections = append(sections, m.renderPendingChip())
	}

	// Input line — plain text, no lipgloss styling on typed chars.
	promptChar := m.theme.PromptNormal.Render("❯")
	if m.textarea.Focused() {
		promptChar = m.theme.PromptActive.Render("❯")
	}
	inputText := StripPartialANSI(m.textarea.Value())
	avail := m.width - 2
	if avail < 1 {
		avail = 1
	}
	wrapped := wrapText(inputText, avail)
	m.textarea.SetHeight(m.inputLineHeight())

	lines := strings.Split(wrapped, "\n")

	var promptSection strings.Builder
	if m.textarea.Focused() {
		visLine, visCol := m.cursorVisualPos(lines, inputText, avail)
		for i, line := range lines {
			if i == 0 {
				promptSection.WriteString(promptChar + " ")
			} else {
				promptSection.WriteString("  ")
			}

			if i == visLine {
				r := []rune(line)
				if visCol > len(r) {
					visCol = len(r)
				}
				promptSection.WriteString(string(r[:visCol]))
				promptSection.WriteString("█")
				promptSection.WriteString(string(r[visCol:]))
			} else {
				promptSection.WriteString(line)
			}
			promptSection.WriteString("\n")
		}
	} else {
		for i, line := range lines {
			if i == 0 {
				promptSection.WriteString(promptChar + " " + line)
			} else {
				promptSection.WriteString("  " + line)
			}
			promptSection.WriteString("\n")
		}
	}
	sections = append(
		sections,
		strings.TrimRight(promptSection.String(), "\n"),
	)

	// Lower separator.
	sections = append(sections, m.renderSeparator(""))

	// Tab bar (only when 2+ sessions).
	if m.tabBar.Visible() {
		sections = append(sections, m.renderTabBar())
	}

	// Status line (indented 2 spaces).
	sections = append(sections, "  "+m.renderStatus())

	result := strings.Join(sections, "\n")

	if m.height > 0 {
		lines := strings.Count(result, "\n") + 1
		if pad := m.height - lines; pad > 0 {
			result += strings.Repeat("\n", pad)
		}
	}

	return result
}

// Renders the slash-command completion list.
func (m Model) renderCompletionPopup() string {
	maxItems := len(m.complMatches)
	budget := m.itemBudget(0, 0)
	if budget < maxItems {
		maxItems = budget
	}

	start := 0
	if len(m.complMatches) > maxItems {
		start = m.complIdx - maxItems/2
		if start+maxItems > len(m.complMatches) {
			start = len(m.complMatches) - maxItems
		}
		if start < 0 {
			start = 0
		}
	}
	end := start + maxItems
	if end > len(m.complMatches) {
		end = len(m.complMatches)
	}

	var b strings.Builder
	for i := start; i < end; i++ {
		cmd := m.complMatches[i]
		prefix := "  "
		if i == m.complIdx {
			prefix = "▸ "
		}
		b.WriteString(fmt.Sprintf("%s%s  %s\n",
			prefix,
			m.theme.StatusValue.Render(cmd.Name),
			m.theme.StatusKey.Render(cmd.Description),
		))
	}

	return strings.TrimSuffix(b.String(), "\n")
}

// Returns a horizontal rule, optionally with a label.
func (m Model) renderSeparator(label string) string {
	width := m.width
	if width <= 0 {
		width = 60
	}
	if label == "" {
		return m.theme.Separator.Render(
			strings.Repeat("─", width),
		)
	}
	prefix := strings.Repeat("─", 3)
	suffixLen := width - len(prefix) - len(label) - 2
	if suffixLen < 0 {
		suffixLen = 0
	}
	suffix := strings.Repeat("─", suffixLen)
	return m.theme.Separator.Render(
		prefix + " " + label + " " + suffix,
	)
}

// Extracts the text fields from output entries.
func outputTexts(entries []outputEntry) []string {
	texts := make([]string, len(entries))
	for i, e := range entries {
		texts[i] = e.text
	}
	return texts
}

// Refreshes ctxStats from the current session and compressor.
func (m *Model) updateCtxStats() {
	if m.session == nil || m.compressor == nil {
		return
	}
	mode := m.compressor.Config()
	cw := m.modelInfo.ContextWindow
	if cw == 0 {
		cw = mode.FallbackContextWindow
	}
	messages := m.session.Messages()
	estimated := m.compressor.EstimateMessages(messages)
	fallback := m.modelInfo.ContextWindow == 0 && cw == mode.FallbackContextWindow

	offloaded := int(m.compressor.OffloadCount.Load())
	storageBytes := int64(offloaded * 512)

	m.ctxStats = &CtxStats{
		EstimatedTokens:   estimated,
		ContextWindow:     cw,
		Compressions:      int(m.compressor.CompressionCount.Load()),
		Mode:              mode.Mode,
		Fallback:          fallback,
		OffloadedMessages: offloaded,
		StorageUsedBytes:  storageBytes,
	}
}

// Renders the ctrl+r reverse-i-search overlay.
func (m Model) renderReverseSearch() string {
	var b strings.Builder
	b.WriteString(m.theme.PopupTitle.Render(" Ctrl-R Search"))
	b.WriteString(m.theme.PopupItem.Render(" query: " + m.reverseSearch.Query()))
	b.WriteString("\n")
	matches := m.reverseSearch.Matches()
	if len(matches) > 0 {
		b.WriteString(strings.Repeat("─", 40) + "\n")
		maxMatches := 5
		budget := m.itemBudget(3, 0)
		if budget < maxMatches {
			maxMatches = budget
		}
		start := 0
		if len(matches) > maxMatches {
			start = m.reverseSearch.SelectedIndex() - maxMatches/2
			if start+maxMatches > len(matches) {
				start = len(matches) - maxMatches
			}
			if start < 0 {
				start = 0
			}
		}
		end := start + maxMatches
		if end > len(matches) {
			end = len(matches)
		}
		for i := start; i < end; i++ {
			prefix := "  "
			if i == m.reverseSearch.SelectedIndex() {
				prefix = "▸ "
			}
			b.WriteString(fmt.Sprintf("%s%s\n", prefix, matches[i]))
		}
		if len(matches) > maxMatches {
			b.WriteString(fmt.Sprintf("  (%d matches)\n", len(matches)))
		}
	}

	return strings.TrimSuffix(b.String(), "\n")
}

// Renders the session tab bar with horizontal scrolling.
func (m Model) renderTabBar() string {
	tabs := m.tabBar.Tabs()
	activeIdx := m.tabBar.ActiveIndex()

	type tabRendered struct {
		str   string
		width int
	}
	renders := make([]tabRendered, len(tabs))
	totalW := 0
	for i, t := range tabs {
		label := t.Label
		switch {
		case t.Status == "ok":
			label += " ✓"
		case t.Status == "error":
			label += " ✗"
		}
		var style lipgloss.Style
		if i == activeIdx {
			style = m.theme.TabActive
		} else if t.Spinning {
			style = m.theme.TabSpin
		} else {
			style = m.theme.TabInactive
		}
		s := style.Render(" " + label + " ")
		renders[i] = tabRendered{s, lipgloss.Width(s)}
		totalW += renders[i].width
	}

	if totalW <= m.width {
		var b strings.Builder
		for _, r := range renders {
			b.WriteString(r.str)
		}
		return b.String()
	}

	indW := 1
	contentW := m.width - 2*indW
	if contentW <= 0 {
		return ""
	}

	activeStart := 0
	for i := 0; i < activeIdx; i++ {
		activeStart += renders[i].width
	}
	activeEnd := activeStart + renders[activeIdx].width

	offset := m.tabBar.ScrollOffset()
	if activeEnd > offset+contentW {
		offset = activeEnd - contentW
	}
	if activeStart < offset {
		offset = activeStart
	}
	if maxOff := totalW - contentW; offset > maxOff {
		offset = maxOff
	}
	if offset < 0 {
		offset = 0
	}
	m.tabBar.SetScrollOffset(offset)

	var b strings.Builder
	pos := 0
	for _, r := range renders {
		endPos := pos + r.width
		if endPos <= offset {
			pos = endPos
			continue
		}
		if pos >= offset+contentW {
			break
		}
		if pos >= offset && endPos <= offset+contentW {
			b.WriteString(r.str)
		}
		pos = endPos
	}

	result := b.String()
	if offset > 0 {
		result = m.theme.TabOverflow.Render("◂") + result
	}
	if offset+contentW < totalW {
		result += m.theme.TabOverflow.Render("▸")
	}
	return result
}

// Switches to the tab with the given ID, swapping
// viewport content between parent and child sessions.
func (m *Model) switchSessionTab(id string) {
	activeID := m.tabBar.ActiveID()
	if activeID == id {
		return
	}
	// Save parent output when leaving parent tab.
	isParent := true
	for _, t := range m.tabBar.Tabs() {
		if t.ID == activeID && t.IsSubagent {
			isParent = false
			break
		}
	}
	if activeID == m.session.ID() || isParent {
		m.parentOutput = m.output
	}
	m.tabBar.Activate(id)
	m.loadTabOutput(id)
}

// Renders the active tab's session messages into m.output.
func (m *Model) loadTabOutput(id string) {
	if id == m.session.ID() && m.parentOutput != nil {
		m.output = m.parentOutput
		m.invalidateRenderCache()
		m.syncViewport()
		return
	}
	sess, ok := m.childSessions[id]
	if !ok {
		return
	}
	msgs := sess.Messages()
	out := make([]outputEntry, 0, len(msgs))
	for _, msg := range msgs {
		kind := "agent"
		switch msg.Role {
		case "user":
			kind = "user"
		case "tool":
			kind = "tool"
		}
		text := msg.Content
		if text == "" && len(msg.ToolCalls) > 0 {
			for _, tc := range msg.ToolCalls {
				if text != "" {
					text += "\n"
				}
				text += fmt.Sprintf("tool: %s(%s)", tc.Name, tc.Args)
			}
		}
		for _, line := range strings.Split(text, "\n") {
			out = append(out, outputEntry{kind: kind, text: line})
		}
	}
	m.output = out
	m.invalidateRenderCache()
	m.syncViewport()
}

// Activates the next tab to the right.
func (m *Model) nextChildTab() {
	tabs := m.tabBar.Tabs()
	active := m.tabBar.ActiveIndex()
	if active < len(tabs)-1 {
		m.switchSessionTab(tabs[active+1].ID)
	}
}

// Activates the previous tab to the left.
func (m *Model) prevChildTab() {
	tabs := m.tabBar.Tabs()
	active := m.tabBar.ActiveIndex()
	if active > 0 {
		m.switchSessionTab(tabs[active-1].ID)
	}
}

// Activates the first non-subagent (parent) tab.
func (m *Model) parentTab() {
	for _, t := range m.tabBar.Tabs() {
		if !t.IsSubagent {
			m.switchSessionTab(t.ID)
			return
		}
	}
}

// Activates the first subagent (child) tab.
func (m *Model) firstChildTab() {
	for _, t := range m.tabBar.Tabs() {
		if t.IsSubagent {
			m.switchSessionTab(t.ID)
			return
		}
	}
}

// Removes all subagent tabs and resets to parent
// session output.
func (m *Model) clearSubagentTabs() {
	for _, t := range m.tabBar.Tabs() {
		if t.IsSubagent {
			m.tabBar.RemoveTab(t.ID)
			delete(m.childSessions, t.ID)
		}
	}
	m.childSessions = make(map[string]*session.Session)
	if m.parentOutput != nil {
		m.output = m.parentOutput
		m.parentOutput = nil
		m.invalidateRenderCache()
		m.syncViewport()
	}
}

// Finds @-refs in text, resolves them, and returns the
// cleaned text plus any resolved content to inject as context.
func (m *Model) resolveReferences(text string) (string, string) {
	var resolved []string
	remaining := text
	for {
		idx := strings.LastIndex(remaining, "@")
		if idx < 0 {
			break
		}
		// Only match @ at word boundary.
		if idx > 0 && remaining[idx-1] != ' ' {
			remaining = remaining[:idx]
			continue
		}
		query := remaining[idx+1:]
		if query == "" {
			break
		}
		// Find the end of the @ref token.
		end := idx + 1
		for end < len(remaining) && remaining[end] != ' ' {
			end++
		}
		alias := remaining[idx+1 : end]
		content, kind, err := m.referenceEngine.Resolve(alias)
		if err == nil && content != "" {
			resolved = append(resolved,
				fmt.Sprintf("[%s @%s]:\n%s", kind, alias, content),
			)
			remaining = remaining[:idx]
		} else {
			break
		}
	}
	if len(resolved) == 0 {
		return text, ""
	}
	cleaned := strings.TrimSpace(remaining)
	return cleaned, strings.Join(resolved, "\n\n")
}

// Renders the command palette with inline filter.
func (m Model) renderPaletteWithFilter() string {
	items := m.commandPalette.Filtered()
	var b strings.Builder
	b.WriteString(m.theme.PopupTitle.Render(" Command Palette") + "\n")
	b.WriteString(m.theme.FilterBox.Render(
		" filter: "+m.commandPalette.Filter()+"_",
	) + "\n")
	b.WriteString(strings.Repeat("─", 40) + "\n")

	maxItems := len(items)
	budget := m.itemBudget(3, 0)
	if budget < maxItems {
		maxItems = budget
	}

	start := 0
	sel := m.commandPalette.SelectedIndex()
	if len(items) > maxItems {
		start = sel - maxItems/2
		if start+maxItems > len(items) {
			start = len(items) - maxItems
		}
		if start < 0 {
			start = 0
		}
	}
	end := start + maxItems
	if end > len(items) {
		end = len(items)
	}

	for i := start; i < end; i++ {
		item := items[i]
		prefix := "  "
		if i == sel {
			prefix = "▸ "
		}
		b.WriteString(fmt.Sprintf("%s%s  %s\n",
			prefix,
			m.theme.PopupItem.Render(item.Name),
			m.theme.PopupDesc.Render(item.Description),
		))
	}
	if len(items) == 0 {
		b.WriteString(m.theme.PopupDesc.Render("  (no matches)") + "\n")
	}

	return strings.TrimSuffix(b.String(), "\n")
}

// Routes key events when the command palette is visible.
func (m Model) handlePaletteKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.commandPalette.Dismiss()
		return m, nil
	case tea.KeyCtrlP:
		// Ctrl+P again dismisses the palette.
		m.commandPalette.Dismiss()
		return m, nil
	case tea.KeyEnter:
		slash := m.commandPalette.Execute()
		if slash == "" {
			m.output = append(m.output, outputEntry{
				kind: "error",
				text: "No command selected.",
			})
			m.syncViewport()
			return m, nil
		}
		// Dispatch through the shared submit path so the command
		// behaves identically to typing it.
		return m, func() tea.Msg { return submitMsg{text: slash} }
	case tea.KeyUp:
		m.commandPalette.MoveUp()
		return m, nil
	case tea.KeyDown:
		m.commandPalette.MoveDown()
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		filter := m.commandPalette.Filter()
		if len(filter) > 0 {
			filter = filter[:len(filter)-1]
		}
		m.commandPalette.SetFilter(filter)
		return m, nil
	}
	// Any printable rune → append to filter.
	if msg.Type == tea.KeyRunes {
		filter := m.commandPalette.Filter() + string(msg.Runes)
		m.commandPalette.SetFilter(filter)
		return m, nil
	}
	return m, nil
}

// Opens the selector with the current platform and model selected.
func (m *Model) openModelSelector(pane modelSelectorPane) tea.Cmd {
	m.selectorVisible = true
	m.selectorPane = pane
	m.selectorPlatformFilter = ""
	m.selectorModelFilter = ""
	m.selectorReasoningFilter = ""
	m.selectorReasoningChanged = false
	m.selectorPlatformChanged = false
	m.selectorModels = nil
	m.selectorError = ""
	m.selectorPlatform = ""
	m.selectorModel = m.model
	if m.configOverrider != nil {
		cfg := m.configOverrider.Config()
		m.selectorPlatform = cfg.Provider
		if cfg.Model != "" {
			m.selectorModel = cfg.Model
		}
	}
	if m.selectorPlatform == "" && m.provider != nil {
		m.selectorPlatform = m.provider.Name()
	}
	if m.selectorPlatform == "opencode_zen" &&
		llm.IsOpenCodeGoModel(m.selectorModel) {
		m.selectorPlatform = llm.OpenCodeGoPlatform
	}
	m.refreshSelectorReasoning(true)
	return m.reloadSelectorModels()
}

// Returns a config copy populated with the pending selector values.
func (m Model) selectorConfig() config.Config {
	cfg := config.DefaultConfig()
	if m.configOverrider != nil {
		cfg = m.configOverrider.Config()
	}
	cfg.Provider = selectorProviderName(m.selectorPlatform)
	cfg.Model = selectorModelForPlatform(
		m.selectorPlatform, m.selectorModel,
	)
	return cfg
}

// Returns the configured provider for a selector platform value.
func selectorProviderName(platform string) string {
	if platform == llm.OpenCodeGoPlatform {
		return "opencode_zen"
	}
	return platform
}

// Returns a model ID routed through the selected OpenCode platform.
func selectorModelForPlatform(platform, model string) string {
	switch platform {
	case llm.OpenCodeGoPlatform:
		return llm.OpenCodeGoModelID(model)
	case "opencode_zen":
		return llm.OpenCodeZenModelID(model)
	default:
		return model
	}
}

// Refreshes the reasoning choice for the selected platform and model.
func (m *Model) refreshSelectorReasoning(reset bool) {
	cfg := m.selectorConfig()
	options := llm.ReasoningOptions(cfg, cfg.Model)
	if reset {
		m.selectorReasoning = llm.EffectiveReasoningEffort(
			cfg, cfg.Model,
		)
	}
	if !containsString(options, m.selectorReasoning) {
		m.selectorReasoning = ""
		m.selectorReasoningChanged = false
	}
	if len(options) == 0 && m.selectorPane == selectorReasoning {
		m.selectorPane = selectorModel
	}
}

// Reports whether values contains value.
func containsString(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// Fetches current model capabilities without blocking an update.
func (m Model) fetchModelInfo() tea.Cmd {
	if m.provider == nil {
		return nil
	}
	provider, model := m.provider, m.model
	platform := provider.Name()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(
			context.Background(), 5*time.Second,
		)
		defer cancel()
		info, err := provider.ModelInfo(ctx, model)
		return modelInfoMsg{
			platform: platform, model: model, info: info, err: err,
		}
	}
}

// Starts a catalog request for the selected platform and model.
func (m *Model) fetchSelectorModels() tea.Cmd {
	generation := m.selectorGeneration
	platform := m.selectorPlatform
	providerName := selectorProviderName(platform)
	model := selectorModelForPlatform(platform, m.selectorModel)
	ctx, cancel := context.WithTimeout(
		context.Background(), 5*time.Second,
	)
	m.selectorCancel = cancel
	var cfg config.Config
	var provider llm.Provider
	if m.provider != nil && m.provider.Name() == providerName {
		provider = m.provider
	} else if m.configOverrider != nil {
		cfg = m.configOverrider.Config()
		cfg.Provider = providerName
		cfg.Model = model
	}
	return func() tea.Msg {
		defer cancel()
		if provider == nil && cfg.Provider != "" {
			var err error
			provider, err = llm.NewProvider(cfg)
			if err != nil {
				return modelCatalogMsg{
					generation: generation, platform: platform,
					err: err,
				}
			}
		}
		lister, ok := provider.(llm.ModelLister)
		if !ok {
			return modelCatalogMsg{
				generation: generation, platform: platform,
				err: fmt.Errorf("platform does not list models"),
			}
		}
		models, err := lister.ListModels(ctx, model)
		return modelCatalogMsg{
			generation: generation, platform: platform,
			models: models, err: err,
		}
	}
}

// Starts a fresh catalog request and invalidates earlier results.
func (m *Model) reloadSelectorModels() tea.Cmd {
	m.cancelSelectorFetch()
	m.selectorGeneration++
	m.selectorLoading = true
	m.selectorError = ""
	return m.fetchSelectorModels()
}

// Delays a catalog request so rapid platform changes collapse to one fetch.
func (m *Model) scheduleSelectorModels() tea.Cmd {
	m.cancelSelectorFetch()
	m.selectorGeneration++
	generation := m.selectorGeneration
	platform := m.selectorPlatform
	m.selectorLoading = true
	m.selectorError = ""
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg {
		return modelCatalogFetchMsg{
			generation: generation, platform: platform,
		}
	})
}

// Cancels a running catalog request, if one exists.
func (m *Model) cancelSelectorFetch() {
	if m.selectorCancel != nil {
		m.selectorCancel()
		m.selectorCancel = nil
	}
}

// Returns the registered provider choices.
func (m Model) selectorPlatforms() []string {
	key, ok := config.LookupKey("provider")
	if !ok {
		return nil
	}
	platforms := append([]string(nil), key.Enum...)
	return append(platforms, llm.OpenCodeGoPlatform)
}

// Returns provider choices matching the platform filter.
func (m Model) filteredSelectorPlatforms() []string {
	var items []string
	filter := strings.ToLower(m.selectorPlatformFilter)
	for _, platform := range m.selectorPlatforms() {
		if filter == "" || fuzzyMatch(platform, filter) {
			items = append(items, platform)
		}
	}
	return items
}

// Returns filtered catalog models and pins the selected model if absent.
func (m Model) filteredSelectorModels() []llm.ModelSummary {
	models := append([]llm.ModelSummary(nil), m.selectorModels...)
	found := false
	for _, model := range models {
		if model.ID == m.selectorModel {
			found = true
			break
		}
	}
	if m.selectorModel != "" && !found {
		models = append([]llm.ModelSummary{{ID: m.selectorModel}}, models...)
	}
	filter := strings.ToLower(m.selectorModelFilter)
	if filter == "" {
		return models
	}
	var filtered []llm.ModelSummary
	for _, model := range models {
		if fuzzyMatch(model.ID, filter) ||
			fuzzyMatch(model.FormatSummary(), filter) {
			filtered = append(filtered, model)
		}
	}
	return filtered
}

// Reports whether the selected model has reasoning choices.
func (m Model) selectorReasoningAvailable() bool {
	cfg := m.selectorConfig()
	return len(llm.ReasoningOptions(cfg, cfg.Model)) > 0
}

// Returns reasoning choices matching the reasoning filter.
func (m Model) filteredSelectorReasoning() []string {
	cfg := m.selectorConfig()
	items := []string{"default"}
	items = append(items, llm.ReasoningOptions(cfg, cfg.Model)...)
	filter := strings.ToLower(m.selectorReasoningFilter)
	if filter == "" {
		return items
	}
	var filtered []string
	for _, item := range items {
		if fuzzyMatch(item, filter) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

// Returns display labels for the active selector pane.
func (m Model) selectorPaneItems() []string {
	switch m.selectorPane {
	case selectorPlatform:
		return m.filteredSelectorPlatforms()
	case selectorReasoning:
		return m.filteredSelectorReasoning()
	default:
		return m.selectorModelLabels()
	}
}

// Returns the filtered model labels with confirmed capability hints.
func (m Model) selectorModelLabels() []string {
	models := m.filteredSelectorModels()
	items := make([]string, len(models))
	selectedModel := selectorModelForPlatform(
		m.selectorPlatform, m.selectorModel,
	)
	for i, model := range models {
		items[i] = model.FormatSummary()
		if model.ID == selectedModel && m.provider != nil &&
			m.provider.Name() == selectorProviderName(m.selectorPlatform) {
			if m.modelInfo.SupportsTools {
				items[i] += "  tools"
			}
			if m.modelInfo.SupportsVision {
				items[i] += "  vision"
			}
		}
	}
	return items
}

// Returns the selected row index in the active pane.
func (m Model) selectorPaneIndex() int {
	items := m.selectorPaneItems()
	selected := m.selectorSelectedValue()
	for i, item := range items {
		if m.selectorPane == selectorModel {
			if models := m.filteredSelectorModels(); i < len(models) &&
				models[i].ID == selected {
				return i
			}
		} else if item == selected {
			return i
		}
	}
	return 0
}

// Reports whether the active pane has a selected visible row.
func (m Model) selectorHasSelection() bool {
	switch m.selectorPane {
	case selectorPlatform:
		return containsString(
			m.filteredSelectorPlatforms(), m.selectorPlatform,
		)
	case selectorModel:
		for _, model := range m.filteredSelectorModels() {
			if model.ID == m.selectorModel {
				return true
			}
		}
		return false
	case selectorReasoning:
		return containsString(
			m.filteredSelectorReasoning(), m.selectorSelectedValue(),
		)
	}
	return false
}

// Returns the selected value for the active pane.
func (m Model) selectorSelectedValue() string {
	switch m.selectorPane {
	case selectorPlatform:
		return m.selectorPlatform
	case selectorReasoning:
		if m.selectorReasoning == "" {
			return "default"
		}
		return m.selectorReasoning
	default:
		return m.selectorModel
	}
}

// Selects value in the active pane and schedules dependent work.
func (m *Model) selectSelectorValue(value string) tea.Cmd {
	m.selectorError = ""
	switch m.selectorPane {
	case selectorPlatform:
		if value == m.selectorPlatform {
			return nil
		}
		m.selectorPlatform = value
		if m.selectorModel != "" {
			m.selectorModel = selectorModelForPlatform(
				value, m.selectorModel,
			)
		}
		m.selectorReasoningChanged = false
		m.selectorPlatformChanged = true
		m.selectorModelFilter = ""
		m.refreshSelectorReasoning(true)
		return m.scheduleSelectorModels()
	case selectorModel:
		if value != m.selectorModel {
			m.selectorModel = value
			m.selectorReasoningChanged = false
			m.refreshSelectorReasoning(true)
		}
	case selectorReasoning:
		next := value
		if value == "default" {
			next = ""
		}
		if next != m.selectorReasoning {
			m.selectorReasoning = next
			m.selectorReasoningChanged = true
		}
	}
	return nil
}

// Moves the active pane selection and schedules dependent work.
func (m *Model) moveSelector(delta int) tea.Cmd {
	items := m.selectorPaneItems()
	if len(items) == 0 {
		return nil
	}
	index := m.selectorPaneIndex()
	if !m.selectorHasSelection() && delta > 0 {
		index = -1
	}
	index += delta
	index = (index%len(items) + len(items)) % len(items)
	if m.selectorPane == selectorModel {
		models := m.filteredSelectorModels()
		return m.selectSelectorValue(models[index].ID)
	}
	return m.selectSelectorValue(items[index])
}

// Updates the active pane filter and selects its first result.
func (m *Model) setSelectorFilter(filter string) tea.Cmd {
	m.selectorError = ""
	switch m.selectorPane {
	case selectorPlatform:
		m.selectorPlatformFilter = filter
		items := m.filteredSelectorPlatforms()
		if len(items) > 0 {
			return m.selectSelectorValue(items[0])
		}
	case selectorModel:
		m.selectorModelFilter = filter
		models := m.filteredSelectorModels()
		if len(models) > 0 {
			return m.selectSelectorValue(models[0].ID)
		}
	case selectorReasoning:
		m.selectorReasoningFilter = filter
		items := m.filteredSelectorReasoning()
		if len(items) > 0 {
			return m.selectSelectorValue(items[0])
		}
	}
	return nil
}

// Returns the filter text for the active pane.
func (m Model) activeSelectorFilter() string {
	switch m.selectorPane {
	case selectorPlatform:
		return m.selectorPlatformFilter
	case selectorReasoning:
		return m.selectorReasoningFilter
	default:
		return m.selectorModelFilter
	}
}

// Closes the selector and invalidates outstanding catalog results.
func (m *Model) closeModelSelector() {
	m.cancelSelectorFetch()
	m.selectorVisible = false
	m.selectorGeneration++
	m.selectorLoading = false
}

// Validates and applies the selected platform, model, and effort.
func (m *Model) applyModelSelector() tea.Cmd {
	if m.running {
		m.selectorError = "wait for the current turn to finish"
		return nil
	}
	if m.configOverrider == nil || m.provider == nil ||
		m.configOverrider.Provider() == nil {
		m.selectorError = "Config override not available."
		return nil
	}
	if m.selectorPlatformChanged && m.selectorLoading {
		m.selectorError = "wait for models to load before applying"
		return nil
	}
	if m.selectorModel == "" {
		m.selectorError = "model is required"
		return nil
	}
	if len(m.selectorPaneItems()) == 0 || !m.selectorHasSelection() {
		m.selectorError = "no selection in active pane"
		return nil
	}
	paths := []string{"provider", "model"}
	provider := selectorProviderName(m.selectorPlatform)
	routedModel := selectorModelForPlatform(
		m.selectorPlatform, m.selectorModel,
	)
	values := []string{provider, routedModel}
	cfg := m.selectorConfig()
	reasoningOptions := llm.ReasoningOptions(cfg, cfg.Model)
	if m.selectorReasoning != "" &&
		!containsString(reasoningOptions, m.selectorReasoning) {
		if len(reasoningOptions) == 0 {
			m.selectorError = "reasoning is not supported for selected model"
		} else {
			m.selectorError = fmt.Sprintf(
				"unsupported reasoning effort %q (want %s)",
				m.selectorReasoning,
				strings.Join(reasoningOptions, "|"),
			)
		}
		return nil
	}
	if len(reasoningOptions) > 0 && m.selectorReasoningChanged {
		paths = append(paths, fmt.Sprintf(
			"models[%q].reasoning_effort", routedModel,
		))
		values = append(values, m.selectorReasoning)
	}
	message, err := m.configOverrider.SetMany(paths, values, agent.SetOptions{})
	if errors.Is(err, agent.ErrModelSelectionUnchanged) {
		m.closeModelSelector()
		return nil
	}
	if err != nil {
		m.selectorError = err.Error()
		return nil
	}
	m.provider = m.configOverrider.Provider()
	m.model = routedModel
	m.modelInfo = llm.ModelInfo{}
	m.refreshConfigCompletions()
	m.closeModelSelector()
	m.output = append(m.output, outputEntry{kind: "agent", text: message})
	m.syncViewport()
	return m.fetchModelInfo()
}

// Handles keyboard input while the selector is open.
func (m Model) handleModelSelectorKey(
	msg tea.KeyMsg,
) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "ctrl+c":
		return m, tea.Quit
	case "esc", "ctrl+o":
		m.closeModelSelector()
		return m, nil
	case "ctrl+r":
		return m, m.reloadSelectorModels()
	case "tab", "shift+tab":
		count := 2
		if m.selectorReasoningAvailable() {
			count = 3
		}
		if msg.String() == "tab" {
			m.selectorPane = (m.selectorPane + 1) % modelSelectorPane(count)
		} else {
			m.selectorPane = (m.selectorPane - 1 +
				modelSelectorPane(count)) % modelSelectorPane(count)
		}
		return m, nil
	case "up":
		return m, m.moveSelector(-1)
	case "down":
		return m, m.moveSelector(1)
	case "enter":
		return m, m.applyModelSelector()
	case "backspace", "delete":
		filter := []rune(m.activeSelectorFilter())
		if len(filter) > 0 {
			filter = filter[:len(filter)-1]
		}
		return m, m.setSelectorFilter(string(filter))
	}
	if msg.Type == tea.KeyRunes {
		return m, m.setSelectorFilter(
			m.activeSelectorFilter() + string(msg.Runes),
		)
	}
	return m, nil
}

// Renders the linked platform, model, and optional reasoning panes.
func (m Model) renderModelSelector() string {
	panes := 2
	if m.selectorReasoningAvailable() {
		panes = 3
	}
	width := m.width
	if width <= 0 {
		width = 80
	}
	paneWidth := (width - (panes-1)*2) / panes
	if paneWidth < 12 {
		paneWidth = 12
	}
	rows := m.itemBudget(3, 2)
	parts := []string{
		m.renderSelectorPane(
			"Platform", m.filteredSelectorPlatforms(),
			m.selectorPlatform, selectorPlatform, paneWidth, rows,
		),
		m.renderSelectorModelPane(paneWidth, rows),
	}
	if panes == 3 {
		selected := m.selectorReasoning
		if selected == "" {
			selected = "default"
		}
		parts = append(parts, m.renderSelectorPane(
			"Reasoning", m.filteredSelectorReasoning(), selected,
			selectorReasoning, paneWidth, rows,
		))
	}
	var b strings.Builder
	b.WriteString(m.theme.PopupTitle.Render(" Model Selector") + "\n")
	b.WriteString(lipgloss.JoinHorizontal(
		lipgloss.Top, parts[0], "  ", parts[1],
		func() string {
			if len(parts) == 3 {
				return "  " + parts[2]
			}
			return ""
		}(),
	) + "\n")
	status := ""
	if m.selectorLoading {
		status = "loading models..."
	} else if m.selectorError != "" {
		status = m.selectorError
	}
	b.WriteString(m.theme.PopupDesc.Render(status) + "\n")
	b.WriteString(m.theme.FilterBox.Render(
		" filter: "+m.activeSelectorFilter()+"_",
	) + "\n")
	b.WriteString(m.theme.PopupDesc.Render(
		" tab: next pane   enter: apply   esc: cancel",
	))
	return b.String()
}

// Renders model labels with confirmed capability hints.
func (m Model) renderSelectorModelPane(width, rows int) string {
	return m.renderSelectorPane(
		"Model", m.selectorModelLabels(), m.selectorModel,
		selectorModel, width, rows,
	)
}

// Renders one selector pane with its visible selection.
func (m Model) renderSelectorPane(
	title string, items []string, selected string,
	pane modelSelectorPane, width, rows int,
) string {
	var b strings.Builder
	heading := m.theme.PopupDesc.Render(" " + title)
	if m.selectorPane == pane {
		heading = m.theme.PopupTitle.Render(" " + title)
	}
	b.WriteString(lipgloss.NewStyle().Width(width).MaxWidth(width).Render(
		heading,
	) + "\n")
	selectedIndex := 0
	selectedFound := false
	if pane == selectorModel {
		models := m.filteredSelectorModels()
		for i, model := range models {
			if model.ID == selected {
				selectedIndex = i
				selectedFound = true
				break
			}
		}
	} else {
		for i, item := range items {
			if item == selected {
				selectedIndex = i
				selectedFound = true
				break
			}
		}
	}
	maxRows := rows
	if maxRows < 1 {
		maxRows = 1
	}
	start := 0
	if len(items) > maxRows {
		start = selectedIndex - maxRows/2
		if start+maxRows > len(items) {
			start = len(items) - maxRows
		}
		if start < 0 {
			start = 0
		}
	}
	end := start + maxRows
	if end > len(items) {
		end = len(items)
	}
	if len(items) == 0 {
		b.WriteString(m.theme.PopupDesc.Render(" (no matches)"))
	} else {
		for i := start; i < end; i++ {
			prefix := "  "
			text := m.theme.PopupItem.Render(items[i])
			if selectedFound && i == selectedIndex {
				prefix = "▸ "
				if m.selectorPane == pane {
					text = m.theme.PopupSelect.Render(items[i])
				}
			}
			line := lipgloss.NewStyle().Width(width).MaxWidth(width).
				Render(prefix + text)
			b.WriteString(line)
			if i+1 < end {
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

// Routes key events when reverse-i-search is visible.
func (m Model) handleReverseSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.Type {
	case tea.KeyEsc:
		m.reverseSearch.Dismiss()
		return m, nil
	case tea.KeyEnter:
		sel := m.reverseSearch.Selected()
		m.reverseSearch.Dismiss()
		if sel != "" {
			m.textarea.SetValue(sel)
		}
		return m, nil
	case tea.KeyCtrlR:
		// Ctrl+R again cycles forward through matches.
		m.reverseSearch.CycleForward()
		return m, nil
	case tea.KeyCtrlS:
		// Ctrl+S cycles backward through matches.
		m.reverseSearch.CycleReverse()
		return m, nil
	case tea.KeyBackspace, tea.KeyDelete:
		q := m.reverseSearch.Query()
		if len(q) > 0 {
			q = q[:len(q)-1]
		}
		m.reverseSearch.SetQuery(q)
		return m, nil
	}
	// Any printable rune → append to query.
	if msg.Type == tea.KeyRunes {
		for _, r := range msg.Runes {
			m.reverseSearch.AddRune(r)
		}
		return m, nil
	}
	return m, nil
}
