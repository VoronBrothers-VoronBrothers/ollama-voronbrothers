package chat

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"net"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	coreagent "github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

var chatSpinnerFrames = []string{".", "..", "..."}

// workingPulseFrames — heartbeat pulse for the persistent "Working" indicator:
// the circle fills up and empties out (~1.4 s/frame, full beat ≈ 5.6 s — calm,
// no strobe).
var workingPulseFrames = []string{"○", "◉", "●", "◉"}

const workingStallThreshold = 15 * time.Second // warn if no event for this long

var chatRuntimeGOOS = runtime.GOOS

const (
	maxPickerItems            = 8
	maxInlineModelPickerItems = 30
	maxSlashCompletions       = 6
	maxPromptHistory          = 50
	idleWorkingDelayTicks     = 4
)

var chatEmptyPrompts = []string{}

type ModelOption struct {
	Name              string
	Description       string
	Recommended       bool
	RequiredPlan      string
	Cloud             bool
	AvailabilityBadge string
	SignInURL         string
}

type Options struct {
	Model                       string
	OpenModelPicker             bool
	ChatID                      string
	Messages                    []api.Message
	Client                      coreagent.ChatClient
	Tools                       *coreagent.Registry
	Skills                      *coreagent.SkillCatalog
	ImportSkills                func(string) (coreagent.SkillImportResult, error)
	ReloadSkills                func() (*coreagent.SkillCatalog, error)
	MCPServers                  func(context.Context) ([]string, error)
	ReloadMCPs                  func(context.Context) ([]string, error)
	ToolRegistryForModel        func(context.Context, string) *coreagent.Registry
	ToolsDisabled               bool
	MultiModalForModel          func(context.Context, string) bool
	ModelOptions                func(context.Context) ([]ModelOption, error)
	OnModelSelected             func(context.Context, string) error
	SystemPromptForModel        func(context.Context, string, *coreagent.Registry, bool) string
	ApprovalPrompter            coreagent.ApprovalPrompter
	EventSinks                  []coreagent.EventSink
	AllowAllTools               bool
	WorkingDir                  string
	RootDir                     string
	Format                      string
	Options                     map[string]any
	Think                       *api.ThinkValue
	KeepAlive                   *api.Duration
	Images                      []api.ImageData
	MultiModal                  bool
	Compactor                   coreagent.Compactor
	ContextWindowTokens         int
	ContextWindowTokensForModel func(context.Context, string, int) int
	PreloadModel                func(context.Context, string, *api.ThinkValue) (int, error)
	CheckCloudModel             func(context.Context, string, string) error
	OpenBrowser                 func(string)
	PollCloudAuth               func(context.Context) (string, bool, error)
	CompactionThreshold         float64
	SystemPrompt                string
	InitialPrompt               string
	// HibernateWakeID is set when this session was relaunched from a hibernation
	// (the watcher passed the parsed wake note as InitialPrompt). It is attached
	// to every run's options as hibernate_wake so `ollama ps` can flag the
	// relaunched model as [awoke:<id>].
	HibernateWakeID string
}

type Result struct {
	ChatID   string
	Messages []api.Message
	// RestartBinary is set when a new_context reset found a rebuilt binary
	// on disk (voron-build.sh replaced the file). The caller re-execs the
	// new binary in the same PID/terminal instead of continuing in-process.
	RestartBinary bool
	// RestartModel and RestartPrompt carry the relaunch arguments.
	RestartModel  string
	RestartPrompt string
}

// Ping-Pong: независимый от heartbeat канал.
//
//nolint:containedctx // chatModel is a Bubble Tea session model; the context is the run-scoped cancellation root.
const (
	pingPongInterval = 240 * time.Second
	pingPongTotal    = 10
)

type chatModel struct {
	ctx          context.Context
	opts         Options
	chatID       string
	messages     []api.Message
	liveMessages []api.Message
	entries      []chatEntry
	workingDir   string
	// restartBinary is set by a new_context reset when a rebuilt binary was
	// detected on disk; Run() re-execs it after p.Run() returns.
	restartBinary bool
	restartModel  string
	restartPrompt string

	input                 []rune
	inputCursor           int
	inputCursorSet        bool
	inputAttachments      []chatInputAttachment
	inputPastedTexts      []chatInputPastedText
	nextImageID           int
	nextAudioID           int
	nextPastedTextID      int
	promptHistory         []string
	promptCursor          int
	promptDraft           []rune
	promptActive          bool
	running               bool
	awaitingModel         bool
	compacting            bool
	lastCompactionTrigger string // последний триггер компакции в сессии (для /prompt)
	cancel                context.CancelFunc
	events                <-chan tea.Msg
	compactEvents         <-chan tea.Msg
	detectedToolCalls     []chatEntry
	scroll                int
	transcriptPinned      bool // reading anchor active; pinnedStart is the absolute line
	pinnedStart           int  // absolute transcript line pinned while reading
	toolOutputMode        bool
	toolOutputOpen        bool
	thinkingDetailsOpen   bool
	flowPrintedLines      int
	thinking              bool
	thinkingPhaseStart    int
	thinkingTokens        int
	runThinkingTokens     int
	runOutputText         string
	runStartEntryIdx      int
	compactingTokens      int
	contextTokens         int
	contextEstimate       bool
	tokensMode            bool
	compactionDisabled    bool
	modelPicker           *chatModelPicker
	modelPickerModels     []ModelOption
	thinkPicker           *chatThinkPicker
	promptDebug           *chatPromptDebug
	approvalPrompt        *chatApprovalPrompt
	approvalController    *chatApprovalController
	approvalState         *coreagent.ApprovalState
	cloudAuthPrompt       *cloudAuthPrompt
	pendingPrompts        []string
	pendingModel          string
	pollingDaemon         bool
	defaultAllowAll       bool
	permissionNotice      string
	selection             chatSelection

	systemPromptDisabled bool
	attachedDocs         string // /add: concatenated text from attached files (txt, md, pdf)

	width              int
	height             int
	status             string
	spinner            int
	tickActive         bool
	preloadingModel    string
	complete           int
	quitting           bool
	openModelOnInit    bool
	quitArmed          bool
	quitArmedKey       string
	escArmed           bool
	eventErrorRendered bool
	autoSendDuration   time.Duration
	lastInputAt        time.Time
	lastEventAt        time.Time // updated on every agent event for stall detection
	modelWaitStartedAt time.Time // when the current server round-trip started (waiting/prefill status)
	autoSendDirty      bool
	initialAutoSend    bool // one-shot: reset to default after InitialPrompt fires
	heartbeatMsg       string
	heartbeatInterval  time.Duration
	heartbeatCount     int         // HBCOUNT-DEFAULT: лимит сообщений (0=безлимит)
	pingPongActive     bool        // /ping-pong: независимый канал, не трогает heartbeat
	pingPongCount      int         // сколько pings осталось отправить (старт = pingPongTotal)
	alarms             []chatAlarm // отложенные будильники модели (alarm tool)
	nextAlarmID        int
	err                error
}

type chatSelectionPoint struct {
	line int
	col  int
}

type chatSelection struct {
	active   bool
	dragging bool
	anchor   chatSelectionPoint
	cursor   chatSelectionPoint
}

func startChatSelection(selection *chatSelection, msg tea.MouseMsg, contains func(tea.MouseMsg) bool, point func(tea.MouseMsg) chatSelectionPoint) {
	if !contains(msg) {
		*selection = chatSelection{}
		return
	}
	p := point(msg)
	*selection = chatSelection{active: true, dragging: true, anchor: p, cursor: p}
}

func dragChatSelection(selection *chatSelection, msg tea.MouseMsg, point func(tea.MouseMsg) chatSelectionPoint, scrollEdge func(tea.MouseMsg)) {
	if !selection.active || !selection.dragging {
		return
	}
	selection.cursor = point(msg)
	scrollEdge(msg)
}

func finishChatSelection(selection *chatSelection, msg tea.MouseMsg, point func(tea.MouseMsg) chatSelectionPoint) {
	if !selection.active || !selection.dragging {
		return
	}
	selection.cursor = point(msg)
	selection.dragging = false
	if selection.anchor == selection.cursor {
		*selection = chatSelection{}
	}
}

type chatInputAttachment struct {
	placeholder string
	kind        string
	data        api.ImageData
}

func Run(ctx context.Context, opts Options) (*Result, error) {
	if opts.RootDir == "" {
		opts.RootDir = opts.WorkingDir
	}

	approvalState := &coreagent.ApprovalState{}
	approvalState.Set(opts.AllowAllTools, nil)

	m := chatModel{
		ctx:                ctx,
		opts:               opts,
		chatID:             opts.ChatID,
		messages:           slices.Clone(opts.Messages),
		workingDir:         opts.WorkingDir,
		approvalState:      approvalState,
		defaultAllowAll:    opts.AllowAllTools,
		autoSendDuration:   600 * time.Second, // AUTOSEND-DEFAULT: 10 min, изменить здесь (поиск: AUTOSEND-DEFAULT)
		heartbeatCount:     100,               // HBCOUNT-DEFAULT: лимит heartbeat-сообщений, изменить здесь
		promptHistory:      initialPromptHistory(ctx, opts),
		status:             "ready",
		openModelOnInit:    opts.OpenModelPicker || (strings.TrimSpace(opts.Model) == "" && opts.ModelOptions != nil),
		tokensMode:         true,
		compactionDisabled: false,
	}
	m.nextImageID, m.nextAudioID = nextInputAttachmentIDsFromMessages(m.messages)
	m.nextPastedTextID = nextInputPastedTextIDFromMessages(m.messages)
	m.entries = entriesFromMessages(m.messages)

	// A hibernated session relaunch: the watcher started us as
	// `ollama tui <model> "<wake prompt>"`. Consume the sleep snapshot so the
	// file never lingers, and remember the wake id so this run is flagged as
	// [awoke:<id>] in `ollama ps` (options.hibernate_wake travels with runs).
	if wake := consumeHibernateWake(opts.InitialPrompt); wake != nil {
		opts.InitialPrompt = wake.Prompt
		opts.HibernateWakeID = wake.ID
	}
	// Context window is resolved post-load (chatModelPreloadDoneMsg) rather than
	// here: for local models /api/ps only reports the running num_ctx after the
	// model loads, and opts.ContextWindowTokens already holds Show's max as a
	// pre-load fallback. Refreshing now would just re-derive that same value
	// (and block construction on a network call).
	m.contextTokens = m.estimatePromptTokens(m.messages, "")
	m.contextEstimate = true
	if m.openModelOnInit {
		updated, cmd := m.openModelPicker("")
		if cmd != nil {
			return nil, errors.New("initial model picker returned an unexpected command")
		}
		m = updated.(chatModel)
	}
	if opts.PreloadModel != nil && strings.TrimSpace(opts.Model) != "" && !m.openModelOnInit {
		m.preloadingModel = strings.TrimSpace(opts.Model)
	}

	// InitialPrompt: pre-fill input and auto-send shortly after TUI starts.
	if opts.InitialPrompt != "" {
		m.input = []rune(opts.InitialPrompt)
		m.autoSendDuration = 1 * time.Second
		m.autoSendDirty = true
		m.initialAutoSend = true
		m.lastInputAt = time.Now()
	}

	p := tea.NewProgram(m, tea.WithReportFocus())
	finalModel, err := p.Run()
	if err != nil {
		return nil, err
	}

	fm := finalModel.(chatModel)
	if fm.err != nil {
		return nil, fm.err
	}
	if fm.restartBinary {
		// Hardcode: new_context always relaunches on a rebuilt binary. The
		// TUI has already quit, so re-exec replaces this process with the
		// new binary in the same PID/terminal. On failure, fall through
		// with the flag so the caller can at least report it.
		if err := reexecNewBinary(fm.restartModel, fm.restartPrompt); err != nil {
			fmt.Fprintf(os.Stderr, "\033[1mwarning:\033[0m binary re-exec failed (%v); continuing in-process\n", err)
		}
	}
	return &Result{ChatID: fm.chatID, Messages: fm.messages, RestartBinary: fm.restartBinary, RestartModel: fm.restartModel, RestartPrompt: fm.restartPrompt}, nil
}

func (m chatModel) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.preloadingModel != "" && m.opts.PreloadModel != nil {
		cmds = append(cmds, preloadModelCmd(m.ctx, m.opts.PreloadModel, m.preloadingModel, m.opts.Think), chatTickCmd())
	}
	if cmd := cloudModelPreflightCmd(m.ctx, m.opts, m.opts.Model, ""); cmd != nil && !m.openModelOnInit {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

func (m chatModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.canEditInput() && isShiftEnterCSI(msg) {
		m.insertInputNewline()
		return m, nil
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		wasSet := m.width > 0 || m.height > 0
		resized := wasSet && (m.width != msg.Width || m.height != msg.Height)
		m.width = msg.Width
		m.height = msg.Height
		// Resize changes maxScroll: re-derive the pinned scroll position so a
		// reading anchor stays on the same absolute line.
		m.syncPinnedScroll()
		if resized {
			return m.withFlowTranscriptRepaint(nil)
		}
		return m.withFlowTranscriptFlush(nil)

	case tea.FocusMsg:
		return m, nil

	case chatTickMsg:
		m.tickActive = false
		if !m.running && !m.compacting && m.preloadingModel == "" {
			if m.autoSendDirty && m.autoSendDuration > 0 {
				if time.Since(m.lastInputAt) >= m.autoSendDuration {
					model, cmd := m.handleSubmit()
					cm := model.(chatModel)
					if cm.initialAutoSend {
						// one-shot: restore default auto-send after InitialPrompt fires
						cm.initialAutoSend = false
						cm.autoSendDuration = 600 * time.Second
						cm.autoSendDirty = false
					}
					return cm, cmd
				}
				cmd := m.scheduleTick()
				return m, cmd
			}
			return m, nil
		}
		m.spinner++
		cmd := m.scheduleTick()
		return m, cmd

	case pingPongTickMsg:
		if !m.running && !m.compacting && m.pingPongActive {
			model, cmd := m.startRun("ping")
			cm := model.(chatModel)
			cmds := []tea.Cmd{}
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			cm.pingPongCount--
			if cm.pingPongCount <= 0 {
				// лимит исчерпан — останавливаем ping-pong
				cm.pingPongActive = false
				cm.pingPongCount = 0
				cm.entries = append(cm.entries, newChatEntry(chatEntry{role: "info", content: fmt.Sprintf("Ping-Pong завершён: %d/%d сообщений отправлено", pingPongTotal, pingPongTotal)}))
			} else {
				cmds = append(cmds, tea.Tick(pingPongInterval, func(time.Time) tea.Msg { return pingPongTickMsg{} }))
			}
			return cm, tea.Batch(cmds...)
		}
		if m.pingPongActive {
			// агент занят — повторим через 2 с (как heartbeat)
			return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return pingPongTickMsg{} })
		}
		return m, nil

	case heartbeatTickMsg:
		if !m.running && !m.compacting && m.heartbeatMsg != "" && m.heartbeatInterval > 0 {
			remaining := m.heartbeatCount - 1 // текущее сообщение засчитывается
			model, cmd := m.startRun(m.heartbeatMsg)
			cm := model.(chatModel)
			if m.heartbeatCount > 0 && remaining <= 0 {
				// лимит исчерпан — останавливаем heartbeat
				cm.heartbeatInterval = 0
				cm.heartbeatMsg = ""
				cm.heartbeatCount = 0
				cmds := []tea.Cmd{}
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
				return cm, tea.Batch(cmds...)
			}
			cm.heartbeatCount = remaining
			next := tea.Tick(m.heartbeatInterval, func(time.Time) tea.Msg { return heartbeatTickMsg{} })
			cmds := []tea.Cmd{next}
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			return cm, tea.Batch(cmds...)
		}
		if m.heartbeatMsg != "" && m.heartbeatInterval > 0 {
			return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return heartbeatTickMsg{} })
		}
		return m, nil

	case alarmFiredMsg:
		idx := -1
		for i, a := range m.alarms {
			if a.id == msg.id {
				idx = i
				break
			}
		}
		if idx < 0 {
			// stale tick (alarm уже доставлен/удалён) — игнорируем.
			return m, nil
		}
		al := m.alarms[idx]
		if !m.running && !m.compacting {
			m.alarms = append(m.alarms[:idx], m.alarms[idx+1:]...)
			deliveryTime := time.Now().Format("2006-01-02 15:04:05")
			wrappedMessage := fmt.Sprintf("[alarm] доставлено в %s\n%s", deliveryTime, al.message)
			model, cmd := m.startRun(wrappedMessage)
			cm := model.(chatModel)
			var cmds []tea.Cmd
			if cmd != nil {
				cmds = append(cmds, cmd)
			}
			cm.entries = append(cm.entries, newChatEntry(chatEntry{role: "info", content: fmt.Sprintf("[alarm] сообщение будильника доставлено в %s", deliveryTime)}))
			return cm, tea.Batch(cmds...)
		}
		// модель занята — безопасно откладываем доставку на 2 с и повторяем (паттерн heartbeat/ping-pong)
		return m, tea.Tick(2*time.Second, func(time.Time) tea.Msg { return msg })

	case chatModelPreloadDoneMsg:
		if msg.model != "" && msg.model != m.preloadingModel {
			return m, nil
		}
		m.preloadingModel = ""
		if msg.err != nil {
			if isUnsupportedThinkingError(msg.err) && thinkRequestsThinking(m.opts.Think) {
				m.opts.Think = &api.ThinkValue{Value: false}
				m.status = fmt.Sprintf("Thinking disabled for %s", msg.model)
				if msg.model != "" && m.opts.PreloadModel != nil {
					m.preloadingModel = msg.model
					return m, tea.Batch(preloadModelCmd(m.ctx, m.opts.PreloadModel, msg.model, m.opts.Think), m.scheduleTick())
				}
				return m, nil
			}
			if !errors.Is(msg.err, context.Canceled) {
				m.status = "error"
				m.entries = append(m.entries, newChatEntry(chatEntry{role: "error", content: fmt.Sprintf("Could not load model: %v", msg.err), err: msg.err.Error()}))
			}
			return m, nil
		}
		if msg.contextWindowTokens > 0 {
			m.updateContextWindowTokens(msg.contextWindowTokens)
		} else {
			m.refreshContextWindowTokens(msg.model)
		}
		return m, nil

	case chatAgentMsg:
		printedLines := m.flowPrintedLines
		var printedTranscript []string
		if printedLines > 0 {
			printedTranscript = slices.Clone(m.transcriptLines(m.viewWidth()))
		}
		m.applyAgentEvent(msg.event)
		return m.withFlowTranscriptRefreshAfter(printedTranscript, printedLines, waitForChatMsg(m.events))

	case chatClipboardErrorMsg:
		if msg.err != nil {
			m.status = "copy failed: " + msg.err.Error()
		}
		return m, nil

	case chatApprovalPromptMsg:
		// Full access may have been enabled while this request was in flight
		// (the user toggled it on after the agent sent the approval request
		// but before this buffered message was handled). In that window
		// togglePermissionMode's auto-resolve sees no open prompt yet, so
		// short-circuit here rather than surfacing a stale approval prompt.
		if m.allowAllToolsEnabled() {
			m.approvalPrompt = &chatApprovalPrompt{request: msg.request, reply: msg.reply}
			return m.resolveApprovalPrompt(chatApprovalChoice{allow: true, allowAll: true})
		}
		printedLines := m.flowPrintedLines
		var printedTranscript []string
		if printedLines > 0 {
			printedTranscript = slices.Clone(m.transcriptLines(m.viewWidth()))
		}
		m.modelPicker = nil
		m.modelPickerModels = nil
		m.openApprovalPrompt(msg)
		return m.withFlowTranscriptRefreshAfter(printedTranscript, printedLines, nil)

	case chatRunDoneMsg:
		// A tool-driven context reset: wipe the dialog and continue in the same
		// session with the message the model prepared for itself.
		if msg.err == nil && msg.result != nil && msg.result.ResetContext != "" {
			// Hardcode: new_context always relaunches on a rebuilt binary. If
			// voron-build.sh replaced the file while we were running, quit
			// the TUI and re-exec the new binary (fresh env, skills, MCP
			// tools and system prompt — all reloaded by the new process).
			// Otherwise fall through to the in-process reset below.
			if binaryReplaced() && m.opts.Model != "" {
				m.restartBinary = true
				m.restartModel = m.opts.Model
				m.restartPrompt = msg.result.ResetContext
				flushModel, flushCmd := m.flowTranscriptFlushCmd()
				m = flushModel
				m.status = "restarting on rebuilt binary…"
				return m, tea.Sequence(flushCmd, tea.Quit)
			}
			resetModel, clearCmd := m.resetChat("new chat")
			if reset, ok := resetModel.(chatModel); ok {
				m = reset
			}
			// Reload skills, tools (MCP) and the system prompt so the fresh context sees current definitions.
			m.reloadForNewContext()
			nextModel, runCmd := m.startRunWithMessages(msg.result.ResetContext, "", []api.Message{{Role: "user", Content: msg.result.ResetContext}}, "", "")
			return nextModel, tea.Batch(clearCmd, runCmd)
		}
		// A tool-driven hibernation: the model asked to free its VRAM/RAM. The
		// watcher is already detached; finish printing this run's transcript and
		// quit the TUI (the programmatic equivalent of ctrl+d twice). The sleep
		// snapshot was written by the tool; nothing else to do here.
		if msg.err == nil && msg.result != nil && msg.result.HibernateWakePrompt != "" {
			m.status = "zZZ hibernating…"
			flushModel, flushCmd := m.flowTranscriptFlushCmd()
			m = flushModel
			return m, tea.Sequence(flushCmd, tea.Quit)
		}
		var alarmTicks []tea.Cmd
		if msg.result != nil {
			for _, a := range msg.result.Alarms {
				id := m.nextAlarmID
				m.nextAlarmID++
				firesAt := time.Now().Add(a.Delay)
				m.alarms = append(m.alarms, chatAlarm{id: id, message: a.Message, firesAt: firesAt})
				alarmTicks = append(alarmTicks, tea.Tick(a.Delay, func(time.Time) tea.Msg { return alarmFiredMsg{id: id} }))
			}
		}
		wasCanceling := m.status == "canceling"
		// capture thinking-phase state before it is reset below, so the
		// token note can say whether reasoning was still running at stop.
		wasThinking := m.thinking
		thinkingTokens := m.runThinkingTokens
		m.finishThinkingEntry()
		// Mark ALL thinking entries in this run that ended on a stop-token (close tag).
		if msg.result != nil && msg.result.Latest.DoneReason == "stop" {
			for i := m.runStartEntryIdx; i < len(m.entries); i++ {
				if m.entries[i].role == "thinking" {
					m.entries[i].stopOnToken = true
					m.entries[i].endedWithCloseTag = true
					m.markEntryDirty(i)
				}
			}
		}
		m.running = false
		m.awaitingModel = false
		m.compacting = false
		m.compactingTokens = 0
		m.cancel = nil
		m.events = nil
		m.approvalController = nil
		m.thinking = false
		m.thinkingTokens = 0
		m.approvalPrompt = nil
		// Leave the final "out N" counter on every assistant message of this run,
		// like thinking blocks leave "Thought (N)" behind.
		for i := m.runStartEntryIdx; i < len(m.entries); i++ {
			if m.entries[i].role == "assistant" {
				m.finalizeMessageLabel(i)
			}
		}
		if msg.result != nil {
			m.messages = msg.result.Messages
			m.liveMessages = nil
			if msg.result.WorkingDir != "" {
				m.workingDir = msg.result.WorkingDir
			}
			// Context window is settled by preload (local num_ctx) or is
			// static (cloud); no refresh needed post-run.
			m.contextTokens = m.estimatePromptTokens(m.messages, "")
			m.contextEstimate = true
			if !messagesEndWithCompactionResult(m.messages) {
				m.applyResponseMetrics(&msg.result.Latest)
			}
			if m.tokensMode {
				// Per-round out counts: each assistant message of this run carries
				// its own token count (like a thinking block shows "Thought (N)"),
				// and the final line's "out" is their sum — all rounds, intermediate
				// reports included; thinking/tools excluded.
				lastIdx := -1
				for i := len(m.entries) - 1; i >= m.runStartEntryIdx; i-- {
					if m.entries[i].role == "assistant" {
						lastIdx = i
						break
					}
				}
				if lastIdx >= 0 {
					totalOut := runOutputTotal(m.entries, m.runStartEntryIdx)
					for i := m.runStartEntryIdx; i < len(m.entries); i++ {
						if m.entries[i].role != "assistant" || i == lastIdx {
							continue
						}
						if n := outputNoteForEntry(&m.entries[i]); n != "" {
							m.entries[i].tokensNote = n
							m.markEntryDirty(i)
						}
					}
					if note := tokensNoteFromResponse(msg.result.Latest, wasThinking, thinkingTokens, totalOut); note != "" {
						m.entries[lastIdx].tokensNote = note
						m.markEntryDirty(lastIdx)
					}
				}
			}
		}
		if msg.result == nil {
			m.finishLiveMessagesForStoppedRun(msg.newMessagesPersisted, msg.persistedMessages)
		}
		if (wasCanceling || isChatContextCanceledError(msg.err)) && msg.result == nil {
			markInterruptedLastAssistant(m.messages)
		}
		if wasCanceling || isChatContextCanceledError(msg.err) {
			// Esc-cancel: continue with the queued prompt if any, so
			// stopping a run doesn't leave pending messages stuck in queue.
			if len(m.pendingPrompts) > 0 {
				next := m.pendingPrompts[0]
				m.pendingPrompts = m.pendingPrompts[1:]
				m.status = "queued"
				return m.startRun(queuedMessagePrefix(next))
			}
			m.status = "Tell the model what to do instead."
			return m.withFlowTranscriptFlush(nil)
		}
		if msg.err != nil && !m.eventErrorRendered {
			m.entries = append(m.entries, newChatEntry(chatEntry{role: "error", content: msg.err.Error(), err: msg.err.Error()}))
		}
		if len(m.pendingPrompts) > 0 {
			if msg.err != nil && isNetworkDownError(msg.err) {
				// Daemon down: don't drain the queue into failing runs.
				// Wait for a healthy /api/tags, then resume with the next prompt.
				m.pollingDaemon = true
				m.status = "waiting for ollama…"
				return m.withFlowTranscriptFlush(daemonPingCmd())
			}
			next := m.pendingPrompts[0]
			m.pendingPrompts = m.pendingPrompts[1:]
			m.status = "queued"
			return m.startRun(queuedMessagePrefix(next))
		}
		if msg.err != nil {
			m.status = "error"
			return m.withFlowTranscriptFlush(nil)
		}
		if len(alarmTicks) > 0 {
			m.status = m.alarmStatusText()
			return m.withFlowTranscriptFlush(tea.Batch(alarmTicks...))
		}
		m.status = "ready"
		return m.withFlowTranscriptFlush(nil)

	case chatCompactDoneMsg:
		return m.finishManualCompaction(msg)

	case chatCompactProgressMsg:
		if msg.tokens > m.compactingTokens {
			m.compactingTokens = msg.tokens
		}
		return m, waitForChatMsg(m.compactEvents)

	case chatEventsClosedMsg:
		if m.compacting {
			return m.Update(chatCompactDoneMsg{err: context.Canceled})
		}
		if m.running {
			return m.Update(chatRunDoneMsg{err: context.Canceled, newMessagesPersisted: true})
		}
		return m, nil

	case daemonPingMsg:
		if !m.pollingDaemon {
			return m, nil
		}
		if msg.err != nil {
			return m, daemonPingCmd() // keep polling
		}
		// Daemon is back up: resume from the front of the queue.
		m.pollingDaemon = false
		if len(m.pendingPrompts) > 0 {
			next := m.pendingPrompts[0]
			m.pendingPrompts = m.pendingPrompts[1:]
			m.status = "queued"
			return m.startRun(queuedMessagePrefix(next))
		}
		m.status = "ready"
		return m.withFlowTranscriptFlush(nil)

	case cloudAuthTickMsg:
		if m.cloudAuthPrompt != nil {
			return m.updateCloudAuthPrompt(msg)
		}
		return m, nil

	case cloudAuthCheckMsg:
		if m.cloudAuthPrompt != nil {
			return m.updateCloudAuthPrompt(msg)
		}
		return m, nil

	case cloudModelPreflightMsg:
		return m.updateCloudModelPreflight(msg)

	case cloudAuthPollMsg:
		if m.cloudAuthPrompt != nil {
			return m.updateCloudAuthPrompt(msg)
		}
		return m, nil

	case tea.MouseMsg:
		return m.updateMouse(msg)

	case tea.KeyMsg:
		return m.updateKey(msg)
	}
	return m, nil
}

func (m chatModel) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if m.promptDebug != nil {
		switch msg.Type {
		case tea.MouseWheelUp:
			m.promptDebug.scroll = clamp(m.promptDebug.scroll-3, 0, m.promptDebugMaxScroll())
		case tea.MouseWheelDown:
			m.promptDebug.scroll = clamp(m.promptDebug.scroll+3, 0, m.promptDebugMaxScroll())
		}
		return m, nil
	}
	if m.modelPicker != nil {
		switch msg.Type {
		case tea.MouseWheelUp:
			m.modelPicker.Move(-3)
		case tea.MouseWheelDown:
			m.modelPicker.Move(3)
		}
		return m, nil
	}
	if !m.mouseInTranscript(msg) && !m.selection.active {
		switch msg.Type {
		case tea.MouseWheelUp:
			m.scrollBy(3)
		case tea.MouseWheelDown:
			m.scrollBy(-3)
		}
		return m, nil
	}
	switch msg.Type {
	case tea.MouseWheelUp:
		m.scrollBy(3)
	case tea.MouseWheelDown:
		m.scrollBy(-3)
	case tea.MouseLeft:
		switch msg.Action {
		case tea.MouseActionPress:
			m.startTranscriptSelection(msg)
		case tea.MouseActionMotion:
			m.dragTranscriptSelection(msg)
		default:
			if msg.Action == 0 {
				m.startTranscriptSelection(msg)
			}
		}
	case tea.MouseMotion:
		m.dragTranscriptSelection(msg)
	case tea.MouseRelease:
		return m, m.finishTranscriptSelection(msg)
	}
	return m, nil
}

func (m chatModel) mouseInTranscript(msg tea.MouseMsg) bool {
	top, height := m.transcriptLayout()
	if msg.X < 0 || msg.X >= m.viewWidth() {
		return false
	}
	return msg.Y >= top && msg.Y < top+height
}

func (m chatModel) mouseTranscriptPoint(msg tea.MouseMsg) chatSelectionPoint {
	top, height := m.transcriptLayout()
	visibleY := clamp(msg.Y-top, 0, max(0, height-1))
	line := m.visibleTranscriptStartLine(m.viewWidth(), height) + visibleY
	col := max(0, msg.X)
	return chatSelectionPoint{line: line, col: col}
}

func (m *chatModel) startTranscriptSelection(msg tea.MouseMsg) {
	startChatSelection(&m.selection, msg, m.mouseInTranscript, m.mouseTranscriptPoint)
}

func (m *chatModel) dragTranscriptSelection(msg tea.MouseMsg) {
	dragChatSelection(&m.selection, msg, m.mouseTranscriptPoint, func(msg tea.MouseMsg) {
		top, height := m.transcriptLayout()
		if msg.Y <= top {
			m.scrollBy(1)
			// Re-anchor to the current start line so edge-scrolling keeps
			// working while a pin is active (syncPinnedScroll would otherwise
			// restore the old scroll position on the next entry change).
			if m.transcriptPinned {
				m.pinnedStart = m.maxScroll() - clamp(m.scroll, 0, m.maxScroll())
			}
		} else if msg.Y >= top+height-1 {
			m.scrollBy(-1)
		}
	})
}

func (m *chatModel) finishTranscriptSelection(msg tea.MouseMsg) tea.Cmd {
	finishChatSelection(&m.selection, msg, m.mouseTranscriptPoint)
	if chatRuntimeGOOS != "windows" || !m.selection.active {
		return nil
	}
	selected := m.selectedTranscriptText(m.viewWidth())
	if strings.TrimSpace(selected) == "" {
		m.selection = chatSelection{}
		return nil
	}
	m.selection = chatSelection{}
	m.status = "copied"
	return copyTextCmd(m.ctx, selected)
}

func (m chatModel) updateKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.promptDebug != nil {
		return m.updatePromptDebug(msg)
	}
	if msg.Type == tea.KeyCtrlO {
		m.toggleInlineTranscriptDetails()
		m.disarmQuit()
		m.disarmEsc()
		return m.withFlowTranscriptRepaint(nil)
	}
	if msg.Type == tea.KeyShiftTab {
		return m.togglePermissionMode()
	}
	if m.approvalPrompt != nil {
		return m.updateApprovalPrompt(msg)
	}
	if m.cloudAuthPrompt != nil {
		return m.updateCloudAuthPrompt(msg)
	}
	if m.modelPicker != nil {
		return m.updateModelPicker(msg)
	}
	if m.thinkPicker != nil {
		return m.updateThinkPicker(msg)
	}
	if msg.Type != tea.KeyCtrlC && msg.Type != tea.KeyCtrlD {
		m.disarmQuit()
	}
	if msg.Type != tea.KeyEsc {
		m.disarmEsc()
	}

	switch msg.Type {
	case tea.KeyCtrlC:
		return m.updateCtrlC()
	case tea.KeyCtrlD:
		return m.updateCtrlD()
	case tea.KeyEsc:
		return m.updateEsc()
	case tea.KeyEnter:
		if msg.Alt {
			m.insertInputNewline()
			return m, nil
		}
		if m.applySlashCompletion() {
			return m, nil
		}
		if m.applyMentionCompletion() {
			return m, nil
		}
		return m.handleSubmit()
	case tea.KeyCtrlJ:
		m.insertInputNewline()
		return m, nil
	case tea.KeyCtrlG:
		return m, nil
	case tea.KeyCtrlP:
		return m.updateUpKey()
	case tea.KeyCtrlN:
		return m.updateDownKey()
	case tea.KeyUp:
		return m.updateUpKey()
	case tea.KeyDown:
		return m.updateDownKey()
	case tea.KeyLeft:
		if msg.Alt {
			m.moveInputCursorWord(-1)
		} else {
			m.moveInputCursorHorizontal(-1)
		}
	case tea.KeyRight:
		if msg.Alt {
			m.moveInputCursorWord(1)
		} else {
			m.moveInputCursorHorizontal(1)
		}
	case tea.KeyCtrlA:
		m.moveInputCursorToLineStart()
	case tea.KeyCtrlE:
		m.moveInputCursorToLineEnd()
	case tea.KeyCtrlB:
		m.moveInputCursorHorizontal(-1)
	case tea.KeyCtrlF:
		m.moveInputCursorHorizontal(1)
	case tea.KeyCtrlLeft:
		m.moveInputCursorWord(-1)
	case tea.KeyCtrlRight:
		m.moveInputCursorWord(1)
	case tea.KeyPgUp:
		m.scrollBy(max(1, m.transcriptHeight()-1))
	case tea.KeyPgDown:
		m.scrollBy(-max(1, m.transcriptHeight()-1))
	case tea.KeyHome:
		m.moveInputCursorToLineStart()
	case tea.KeyEnd:
		m.moveInputCursorToLineEnd()
	case tea.KeyCtrlHome:
		m.scroll = m.maxScroll()
		if m.scroll > 0 {
			// Anchor at the very top of the transcript.
			m.transcriptPinned = true
			m.pinnedStart = 0
		}
	case tea.KeyCtrlEnd:
		m.scroll = 0
		m.transcriptPinned = false
	case tea.KeyBackspace, tea.KeyCtrlH:
		m.resetPromptHistoryCursor()
		if msg.Alt {
			m.deleteInputWordBackward()
		} else {
			m.deleteInputBackward()
		}
	case tea.KeyCtrlW:
		m.resetPromptHistoryCursor()
		m.deleteInputWordBackward()
	case tea.KeyCtrlU:
		m.resetPromptHistoryCursor()
		m.clearInput()
	case tea.KeyCtrlK:
		m.resetPromptHistoryCursor()
		m.deleteInputForward()
	case tea.KeyDelete:
		m.resetPromptHistoryCursor()
		m.deleteInputForward()
	case tea.KeyTab:
		m.applyCompletion()
	case tea.KeySpace:
		m.insertInputRunes([]rune{' '})
	case tea.KeyRunes:
		if !msg.Alt || !m.handleInputAltRunes(msg.Runes) {
			m.insertInputRunesFromKey(msg.Runes, msg.Paste)
		}
	}
	// Schedule a tick if auto-send is waiting and no tick active yet
	if m.autoSendDirty && !m.tickActive && m.autoSendDuration > 0 {
		return m, m.scheduleTick()
	}
	return m, nil
}

func (m *chatModel) toggleInlineTranscriptDetails() {
	m.toolOutputMode = true
	m.toolOutputOpen = !m.toolOutputOpen
	m.applyToolOutputMode()
	m.thinkingDetailsOpen = !m.thinkingDetailsOpen
	m.applyThinkingDetails()
	m.selection = chatSelection{}
	m.scroll = 0
	m.transcriptPinned = false
}

func (m chatModel) updateCtrlC() (tea.Model, tea.Cmd) {
	if len(m.input) > 0 {
		m.clearInput()
		m.resetPromptHistoryCursor()
		m.disarmQuit()
		m.status = "ready"
		return m, nil
	}
	if (m.running || m.compacting) && m.cancel != nil {
		m.cancel()
		m.disarmQuit()
		m.status = "canceling"
		return m, nil
	}
	if !m.quitArmed || m.quitArmedKey != "ctrl+c" {
		m.armQuit("ctrl+c", "press ctrl+c again to quit")
		return m, nil
	}
	m.quitting = true
	return m, m.quitCmd()
}

func (m chatModel) updateCtrlD() (tea.Model, tea.Cmd) {
	if len(m.input) > 0 {
		return m, nil
	}
	if !m.quitArmed || m.quitArmedKey != "ctrl+d" {
		m.armQuit("ctrl+d", "press ctrl+d again to quit")
		return m, nil
	}
	m.quitting = true
	if (m.running || m.compacting) && m.cancel != nil {
		m.cancel()
	}
	return m, m.quitCmd()
}

func (m chatModel) quitCmd() tea.Cmd {
	return tea.Quit
}

// alarmStatusText — текст статуса «будильник установлен» с временем ближайшего
// срабатывания, чтобы пользователь видел когда его разбудят.
func (m *chatModel) alarmStatusText() string {
	if len(m.alarms) == 0 {
		return "alarm set (will wake you later)"
	}
	next := m.alarms[0].firesAt
	for _, a := range m.alarms[1:] {
		if a.firesAt.Before(next) {
			next = a.firesAt
		}
	}
	return fmt.Sprintf("alarm set → %s (через %s)", next.Format("15:04:05"), humanDuration(time.Until(next)))
}

// humanDuration — «8м» / «1ч 12м» из длительности.
func humanDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	min := int(d.Minutes()) + 1 // округляем вверх, «меньше минуты» показываем как 1м
	if min < 1 {
		min = 1
	}
	if h := min / 60; h > 0 {
		return fmt.Sprintf("%dч %dм", h, min%60)
	}
	return fmt.Sprintf("%dм", min)
}

func (m *chatModel) armQuit(key, status string) {
	m.quitArmed = true
	m.quitArmedKey = key
	m.status = status
}

func (m chatModel) updateEsc() (tea.Model, tea.Cmd) {
	if (m.running || m.compacting) && m.cancel != nil {
		// Double-esc pause: first esc arms a warning, second esc cancels the
		// run and pauses the session ("Tell the model what to do instead.").
		if !m.escArmed {
			m.escArmed = true
			m.status = "press esc again to pause the run"
			return m, nil
		}
		m.cancel()
		m.disarmQuit()
		m.escArmed = false
		m.status = "canceling"
		return m, nil
	}
	if !m.escArmed {
		m.escArmed = true
		switch {
		case len(m.input) > 0:
			m.status = "press esc again to clear input"
		default:
			m.status = "ready"
		}
		return m, nil
	}

	m.escArmed = false
	cleared := false
	if len(m.input) > 0 {
		m.clearInput()
		m.resetPromptHistoryCursor()
		cleared = true
	}
	if cleared {
		m.status = "ready"
	} else {
		m.status = "ready"
	}
	return m, nil
}

func (m *chatModel) clearInput() {
	m.input = nil
	m.inputCursor = 0
	m.inputCursorSet = false
	m.inputAttachments = nil
	m.inputPastedTexts = nil
	m.complete = 0
}

func (m chatModel) updateUpKey() (tea.Model, tea.Cmd) {
	if m.promptActive && m.movePromptHistory(-1) {
		return m, nil
	}
	if m.moveCompletion(-1) {
		return m, nil
	}
	if m.moveInputCursorVertical(-1) {
		return m, nil
	}
	if slices.Contains(m.input, '\n') {
		return m, nil
	}
	m.movePromptHistory(-1)
	return m, nil
}

func (m chatModel) updateDownKey() (tea.Model, tea.Cmd) {
	if m.promptActive && m.movePromptHistory(1) {
		return m, nil
	}
	if m.moveCompletion(1) {
		return m, nil
	}
	if m.moveInputCursorVertical(1) {
		return m, nil
	}
	if slices.Contains(m.input, '\n') {
		return m, nil
	}
	m.movePromptHistory(1)
	return m, nil
}

func (m chatModel) View() string {
	if m.quitting {
		return ""
	}

	width, height := m.viewSize()

	if m.promptDebug != nil {
		return m.renderPromptDebug(width, height)
	}
	if m.modelPicker != nil && m.openModelOnInit {
		return m.renderModelPicker(width)
	}
	if m.cloudAuthPrompt != nil {
		return m.renderCloudAuthPrompt(width)
	}
	if m.thinkPicker != nil {
		return m.renderThinkPicker(width)
	}
	return m.flowView(width)
}

func (m chatModel) flowView(width int) string {
	allTranscriptLines := m.transcriptLines(width)
	bottomLines := m.bottomLines(width, 0)
	bottomGap := transcriptInputGap(0, len(bottomLines), len(allTranscriptLines))

	printed := clamp(m.flowPrintedLines, 0, len(allTranscriptLines))
	lines := slices.Clone(allTranscriptLines[printed:])
	for range bottomGap {
		lines = append(lines, "")
	}
	lines = append(lines, bottomLines...)
	return strings.Join(lines, "\n")
}

func (m chatModel) withFlowTranscriptFlush(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	next, printCmd := m.flowTranscriptFlushCmd()
	return next, tea.Batch(printCmd, cmd)
}

func (m chatModel) withFlowTranscriptRepaint(cmd tea.Cmd) (tea.Model, tea.Cmd) {
	if m.flowPrintedLines == 0 {
		return m.withFlowTranscriptFlush(cmd)
	}
	m.flowPrintedLines = 0
	next, printCmd := m.flowTranscriptFlushCmd()
	return next, tea.Sequence(tea.ClearScreen, printCmd, cmd)
}

func (m chatModel) withFlowTranscriptRefreshAfter(before []string, printed int, cmd tea.Cmd) (tea.Model, tea.Cmd) {
	next, printCmd := m.flowTranscriptRefreshAfterCmd(before, printed)
	return next, tea.Batch(printCmd, cmd)
}

func (m chatModel) flowTranscriptRefreshAfterCmd(before []string, printed int) (chatModel, tea.Cmd) {
	width := m.viewWidth()
	after := m.transcriptLines(width)
	start := flowTranscriptChangedPrefixStart(before, after, printed)
	if start < 0 {
		return m.flowTranscriptFlushCmd()
	}

	printed = clamp(printed, 0, len(before))
	start = clamp(start, 0, len(after))
	rewind := printed - start
	if rewind <= 0 {
		return m.flowTranscriptFlushCmd()
	}

	flushCount := m.flowTranscriptFlushCount(after, width)
	flushCount = clamp(flushCount, start, len(after))
	rewriteLines := slices.Clone(after[start:flushCount])
	m.flowPrintedLines = flushCount
	return m, tea.Printf("%s", flowTranscriptRewriteSequence(rewind, rewriteLines))
}

func flowTranscriptChangedPrefixStart(before, after []string, printed int) int {
	printed = clamp(printed, 0, len(before))
	if printed == 0 {
		return -1
	}
	limit := min(printed, len(after))
	for i := range limit {
		if before[i] != after[i] {
			return i
		}
	}
	if len(after) < printed {
		return len(after)
	}
	return -1
}

func flowTranscriptRewriteSequence(rewind int, lines []string) string {
	var b strings.Builder
	if rewind > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", rewind)
	}
	b.WriteString("\r\x1b[J")
	b.WriteString(strings.Join(lines, "\n"))
	return b.String()
}

func (m chatModel) flowTranscriptFlushCmd() (chatModel, tea.Cmd) {
	if m.promptDebug != nil || m.modelPicker != nil || m.thinkPicker != nil || m.cloudAuthPrompt != nil {
		return m, nil
	}
	width := m.viewWidth()
	lines := m.transcriptLines(width)
	if len(lines) == 0 {
		m.flowPrintedLines = 0
		return m, nil
	}
	m.flowPrintedLines = clamp(m.flowPrintedLines, 0, len(lines))
	flushCount := m.flowTranscriptFlushCount(lines, width)
	if flushCount <= m.flowPrintedLines {
		return m, nil
	}
	pending := strings.Join(lines[m.flowPrintedLines:flushCount], "\n")
	m.flowPrintedLines = flushCount
	return m, tea.Println(pending)
}

func (m chatModel) flowTranscriptFlushCount(lines []string, width int) int {
	holdFrom := m.flowTranscriptHoldEntryIndex()
	if holdFrom < 0 {
		return len(lines)
	}
	clone := m
	clone.entries = slices.Clone(m.entries[:holdFrom])
	clone.selection = chatSelection{}
	return len(clone.transcriptLines(width))
}

func (m chatModel) flowTranscriptHoldEntryIndex() int {
	if !m.running && !m.compacting {
		return -1
	}
	if len(m.entries) == 0 {
		return -1
	}
	index := len(m.entries) - 1
	entry := m.entries[index]
	switch entry.role {
	case "assistant":
		if entry.content != "" {
			return index
		}
	case "tool":
		if isToolActiveStatus(entry.status) {
			return index
		}
	case "thinking":
		if entry.status == "running" {
			return index
		}
	}
	return -1
}

func (m chatModel) emptyChatHint() string {
	if len(chatEmptyPrompts) == 0 {
		return "Try asking the agent to inspect files, run tools, or explain a repo."
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(m.chatID))
	prompt := chatEmptyPrompts[int(h.Sum32())%len(chatEmptyPrompts)]
	return prompt
}

func (m chatModel) headerLines() []string {
	return nil
}

func (m *chatModel) resetChat(status string) (tea.Model, tea.Cmd) {
	m.messages = nil
	m.liveMessages = nil
	m.entries = nil
	m.inputAttachments = nil
	m.inputPastedTexts = nil
	m.modelPicker = nil
	m.modelPickerModels = nil
	m.approvalController = nil
	m.resetApprovalState()
	m.nextImageID = 0
	m.nextAudioID = 0
	m.nextPastedTextID = 1
	m.resetPromptHistoryCursor()
	m.resetWorkingDir()
	m.opts.AllowAllTools = m.defaultAllowAll
	m.permissionNotice = ""
	m.thinking = false
	m.thinkingTokens = 0
	m.runThinkingTokens = 0
	m.runOutputText = ""
	m.contextTokens = 0
	m.contextEstimate = true
	m.scroll = 0
	m.transcriptPinned = false
	m.flowPrintedLines = 0
	m.status = status
	return *m, tea.ClearScreen
}

func (m *chatModel) resetWorkingDir() {
	if m.opts.RootDir != "" {
		m.workingDir = m.opts.RootDir
		return
	}
	m.workingDir = m.opts.WorkingDir
}

// daemonPingCmd probes the daemon via /api/tags. Used to wait for ollama
// to come back instead of cascading queued prompts into failing runs.
func daemonPingCmd() tea.Cmd {
	return func() tea.Msg {
		c, err := api.ClientFromEnvironment()
		if err != nil {
			return daemonPingMsg{err: err}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err = c.List(ctx)
		return daemonPingMsg{err: err}
	}
}

// isNetworkDownError reports whether a run error means the ollama daemon
// was unreachable (connection refused / unexpected EOF), not a model or
// request problem.
func isNetworkDownError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "connection refused") || strings.Contains(msg, "unexpected EOF") || strings.Contains(msg, "ECONNREFUSED")
}

func (m *chatModel) startRun(input string) (tea.Model, tea.Cmd) {
	displayInput, message, err := m.userMessageFromInput(input, input)
	if err != nil {
		m.entries = append(m.entries, newChatEntry(chatEntry{role: "error", content: err.Error(), err: err.Error()}))
		m.status = "error"
		return *m, nil
	}
	return m.startRunWithMessages(displayInput, message.Content, []api.Message{message}, "", "")
}

func (m *chatModel) userMessageFromInput(displayInput, userInput string) (string, api.Message, error) {
	content := m.expandPastedTextPlaceholders(userInput)
	images := slices.Clone(m.opts.Images)
	preloaded := len(images)
	placeholderAttachments := m.activeInputAttachmentsFor(userInput)
	for _, attachment := range placeholderAttachments {
		images = append(images, attachment.data)
	}
	extracted := 0

	// Путь изображения остаётся текстом в content; модель сама вызовет view_image.
	// if m.opts.MultiModal {
	// 	cleaned, files, err := filedata.ExtractWithFiles(content)
	// 	if err != nil {
	// 		return "", api.Message{}, err
	// 	}
	// 	content = cleaned
	// 	extracted = len(files)
	// 	for _, file := range files {
	// 		images = append(images, file.Data)
	// 	}
	// }
	m.opts.Images = nil
	m.inputAttachments = nil
	m.inputPastedTexts = nil

	if len(images) > 0 {
		base := displayInput
		if extracted > 0 {
			base = content
		}
		if len(placeholderAttachments) > 0 && extracted == 0 && preloaded == 0 {
			displayInput = strings.TrimSpace(content)
		} else {
			displayInput = chatDisplayInputWithAttachments(base, len(images))
		}
	}

	return displayInput, api.Message{Role: "user", Content: content, Images: images}, nil
}

func chatDisplayInputWithAttachments(input string, count int) string {
	note := fmt.Sprintf("[attached %d file%s]", count, pluralSuffix(count))
	input = strings.TrimSpace(input)
	if input == "" {
		return note
	}
	return input + "\n\n" + note
}

func pluralSuffix(count int) string {
	if count == 1 {
		return ""
	}
	return "s"
}

func (m *chatModel) startSkillRun(name, prompt string) (tea.Model, tea.Cmd) {
	name = strings.TrimSpace(name)
	prompt = strings.TrimSpace(prompt)
	// The skill instructions are delivered via the synthetic tool result that
	// follows this user turn, so this message orients the model rather than
	// re-requesting the skill. When a prompt is supplied it becomes the task.
	content := prompt
	if content == "" {
		content = "The " + name + " skill is loaded; follow its instructions for this request."
	}
	message := api.Message{Role: "user", Content: content}
	displayInput := "/" + name
	if prompt != "" {
		displayInput = "/" + name + " " + prompt
	}
	return m.startRunWithMessages(displayInput, "", []api.Message{message}, "", name)
}

func (m *chatModel) startRunWithMessages(displayInput, historyInput string, newMessages []api.Message, extraSystemPrompt, skillName string) (tea.Model, tea.Cmd) {
	m.addPromptHistory(historyInput)
	m.entries = append(m.entries, newChatEntry(chatEntry{role: "user", content: displayInput, startedAt: time.Now()}))
	if len(newMessages) > 1 {
		m.entries = append(m.entries, entriesFromMessages(newMessages[1:])...)
	}
	m.running = true
	m.awaitingModel = true
	m.runStartEntryIdx = len(m.entries)
	m.status = "running"
	m.spinner = 0
	m.scroll = 0
	m.transcriptPinned = false
	m.detectedToolCalls = nil
	m.thinking = false
	m.thinkingTokens = 0
	m.runThinkingTokens = 0
	m.runOutputText = ""
	m.eventErrorRendered = false
	systemPrompt := m.systemPrompt(extraSystemPrompt)
	m.liveMessages = append(slices.Clone(m.messages), newMessages...)
	m.contextTokens = m.estimatePromptTokens(m.liveMessages, systemPrompt)
	m.contextEstimate = true

	runCtx, cancel := context.WithCancel(m.ctx)
	m.cancel = cancel
	events := make(chan tea.Msg, 128)
	m.events = events
	m.approvalController = newChatApprovalController(events, m.ensureApprovalState())

	var newMessagesPersisted bool
	eventSinks := []coreagent.EventSink{chatEventSink{ctx: runCtx, ch: events, newMessagesPersisted: &newMessagesPersisted}}
	eventSinks = append(eventSinks, m.opts.EventSinks...)

	session := &coreagent.Session{
		Client:           m.opts.Client,
		EventSinks:       eventSinks,
		Tools:            m.opts.Tools,
		Skills:           m.opts.Skills,
		DisableTools:     m.opts.ToolsDisabled,
		ApprovalPrompter: m.approvalPrompterForRun(m.approvalController),
		ApprovalState:    m.ensureApprovalState(),
		WorkingDir:       m.currentWorkingDir(),
		Compactor:        m.opts.Compactor,
	}
	opts := coreagent.RunOptions{
		ChatID:                m.chatID,
		Model:                 m.opts.Model,
		SystemPrompt:          systemPrompt,
		Messages:              slices.Clone(m.messages),
		NewMessages:           slices.Clone(newMessages),
		Format:                m.opts.Format,
		Options:               m.runOptions(),
		Think:                 m.opts.Think,
		KeepAlive:             m.opts.KeepAlive,
		SkillName:             skillName,
		DisableAutoCompaction: m.compactionDisabled,
	}

	persistedMessages := make([]api.Message, 0, len(m.messages)+len(newMessages))
	persistedMessages = append(persistedMessages, slices.Clone(m.messages)...)
	persistedMessages = append(persistedMessages, slices.Clone(newMessages)...)
	go func() {
		defer close(events)
		// A panic inside the agent must not take down the whole TUI: turn it
		// into a normal run error, logged to ~/.ollama/agent/crashes, so the
		// chat stays usable and the trace survives an unattended run.
		defer func() {
			if r := recover(); r != nil {
				panicErr := coreagent.NewPanicError(r, "tui.run")
				select {
				case events <- chatRunDoneMsg{err: panicErr, newMessagesPersisted: newMessagesPersisted, persistedMessages: persistedMessages}:
				case <-runCtx.Done():
				}
			}
		}()
		result, err := session.Run(runCtx, opts)
		select {
		case events <- chatRunDoneMsg{result: result, err: err, newMessagesPersisted: newMessagesPersisted, persistedMessages: persistedMessages}:
		case <-runCtx.Done():
		}
	}()

	tickCmd := m.scheduleTick()
	flushModel, flushCmd := m.flowTranscriptFlushCmd()
	*m = flushModel
	return *m, tea.Batch(flushCmd, waitForChatMsg(events), tickCmd)
}

func (m *chatModel) finishLiveMessagesForStoppedRun(promote bool, persistedMessages []api.Message) {
	if len(m.liveMessages) == 0 {
		return
	}
	if promote {
		if len(persistedMessages) > 0 {
			m.messages = slices.Clone(persistedMessages)
		} else if !messagesHavePendingToolCalls(m.liveMessages) {
			m.messages = slices.Clone(m.liveMessages)
		}
	}
	m.liveMessages = nil
	m.contextTokens = m.estimatePromptTokens(m.messages, "")
	m.contextEstimate = true
}

func messagesHavePendingToolCalls(messages []api.Message) bool {
	pending := map[string]struct{}{}
	for _, msg := range messages {
		if msg.Role == "assistant" {
			for _, call := range msg.ToolCalls {
				pending[call.ID] = struct{}{}
			}
		}
		if msg.Role == "tool" && msg.ToolCallID != "" {
			delete(pending, msg.ToolCallID)
		}
	}
	return len(pending) > 0
}

const interruptedMarker = "\n[interrupted by user]"

// markInterruptedLastAssistant appends a marker to the last assistant message
// so that on subsequent runs the model knows the response was cut off by the
// user pressing ESC, preventing context pollution (cascade degradation).
func markInterruptedLastAssistant(messages []api.Message) {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "assistant" {
			if !strings.HasSuffix(messages[i].Content, interruptedMarker) {
				messages[i].Content += interruptedMarker
			}
			return
		}
	}
}

func (m *chatModel) disarmQuit() {
	if !m.quitArmed {
		return
	}
	m.quitArmed = false
	m.quitArmedKey = ""
	if strings.HasPrefix(m.status, "press ctrl+") && strings.HasSuffix(m.status, "again to quit") {
		m.status = "ready"
	}
}

func (m *chatModel) disarmEsc() {
	if !m.escArmed {
		return
	}
	m.escArmed = false
	if strings.HasPrefix(m.status, "press esc again") {
		m.status = "ready"
	}
}

func (m chatModel) canEditInput() bool {
	return m.promptDebug == nil && m.approvalPrompt == nil && m.cloudAuthPrompt == nil && m.modelPicker == nil && m.thinkPicker == nil
}

func isChatContextCanceledError(err error) bool {
	return err != nil && (errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "context canceled"))
}
