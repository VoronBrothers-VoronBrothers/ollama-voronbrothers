package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/cmd/config"
	"github.com/ollama/ollama/envconfig"
	"github.com/ollama/ollama/internal/modelref"
)

type ChatClient interface {
	Chat(context.Context, *api.ChatRequest, api.ChatResponseFunc, ...func()) error
}

type Session struct {
	Client           ChatClient
	EventSinks       []EventSink
	Tools            *Registry
	Skills           *SkillCatalog
	DisableTools     bool
	ApprovalPrompter ApprovalPrompter
	ApprovalState    *ApprovalState
	WorkingDir       string
	Compactor        Compactor

	dialogMu  sync.Mutex
	dialogLog *dialogLogger // continuous JSONL log of every message (debug-dialog feature)
}

type RunOptions struct {
	ChatID       string
	Model        string
	SystemPrompt string
	Messages     []api.Message
	NewMessages  []api.Message
	Format       string
	Options      map[string]any
	Think        *api.ThinkValue
	KeepAlive    *api.Duration
	// SkillName loads a catalog skill as an ordered synthetic tool call/result
	// before the first model request for this run.
	SkillName string
	// MaxToolRounds limits consecutive model/tool cycles. A positive value is
	// an explicit limit. Zero selects the model-specific default: local models
	// use the default guard and cloud models are unlimited. A negative value
	// disables the guard for tests or special callers.
	MaxToolRounds int
	// DisableAutoCompaction turns off automatic compaction for this run while
	// keeping the compactor available for manual compaction and for the
	// context-window based tool output budgets.
	DisableAutoCompaction bool
}

type RunResult struct {
	Messages   []api.Message
	Latest     api.ChatResponse
	WorkingDir string
	// ResetContext is set when a tool asked to drop the conversation and
	// continue with this text as the first message of the new context.
	ResetContext string
	// Alarms are scheduled self-messages (alarm tool) for the caller to deliver
	// back to the model after their delay elapses.
	Alarms []*ToolAlarm
	// HibernateWakePrompt is set when a tool asked this session to hibernate:
	// the caller (TUI) should finish the transcript, quit (freeing VRAM/RAM),
	// and a detached watcher will relaunch the model with this text as its
	// first message (the parsed contents of the sleep-note snapshot).
	HibernateWakePrompt string
}

const (
	defaultMaxToolRounds              = 1000
	maxToolResultRunes                = 60000
	smallContextToolResultRunes       = 6000
	tinyContextToolResultRunes        = 3200
	smallContextToolResultTokenWindow = 8192
	tinyContextToolResultTokenWindow  = 4096
	toolTruncationMarkerReserveTokens = 64
	toolOutputFullOmissionPrefix      = "[tool output truncated: output omitted because the context is full;"
	toolOutputTruncationHint          = "Use a narrower command, line range, or search query if more detail is needed."
)

// Pre-compaction warning window: warn the model once, with a token margin
// of headroom before the hard compaction threshold, so it has real room to
// hand its context over via new_context instead of being compacted blind.
// The margin scales with the context window (10%), clamped to [2k, 16k]:
// small windows still get a usable warning band, huge ones don't waste it.
func preCompactionWarningMargin(windowTokens int) int {
	if windowTokens <= 0 {
		return 0
	}
	margin := windowTokens / 10
	return max(2048, min(margin, 16384))
}

// preCompactionWarningSuffix is appended to the pre-compaction warning when the
// new_context tool is available and OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT is
// on: it tells the model it may hand its context over via new_context before
// the history gets compacted. The post-compaction summary notice is NOT
// modified — after compaction there is nothing to hand over.
const preCompactionWarningSuffix = " If anything matters for the rest of the task, save it to disk now (notes or files) and call the new_context tool with that context so the session continues with a fresh history. Otherwise keep working; you may also wait for compaction."

// isPreCompactionWarning marks the injected warning so it is not re-injected
// and is archived (not kept as a live suffix) by compaction.
const preCompactionWarningMarker = "[pre-compaction warning]"

func isPreCompactionWarning(msg api.Message) bool {
	return msg.Role == "user" && strings.HasPrefix(msg.Content, preCompactionWarningMarker)
}

// preCompactionWarningMessage builds the user message that warns the model the
// context is nearly full and compaction is coming. Without the new_context tool
// the model still receives a short notice — only the tool offer is omitted.
func preCompactionWarningMessage(hasNewContext bool) api.Message {
	content := preCompactionWarningMarker + " Your context is nearly full. A compaction will run soon: the history will be compressed by a fresh summarizer that does not know what you still need."
	if hasNewContext {
		content += preCompactionWarningSuffix
	}
	return api.Message{Role: "user", Content: content}
}

type toolOutputOverflow struct {
	toolName   string
	toolCallID string
	content    string
}

type toolBatchResult struct {
	messages  []api.Message
	stop      toolExecutionStop
	overflows []toolOutputOverflow
	// resetContext carries the message a reset_context-style tool wants as the
	// first user message of the new, empty context.
	resetContext string
	// alarms are scheduled self-messages (alarm tool) to be delivered back to
	// the model by the caller after their delay elapses; non-terminal for run.
	alarms []*ToolAlarm
	// hibernateWake is the parsed wake-up prompt of a hibernate-style tool:
	// terminal for the run — the caller finishes the transcript and quits the
	// TUI, a detached watcher relaunches the model with this text later.
	hibernateWake string
}

// toolExecutionStop is the batch-level outcome for a group of tool calls,
// distinct from per-call Event.Status values. The values overlap with
// runFinish.status ("denied", "canceled") because a denied or canceled
// batch also terminates the run with the matching status.
type toolExecutionStop string

const (
	toolExecutionDenied    toolExecutionStop = "denied"
	toolExecutionCanceled  toolExecutionStop = "canceled"
	toolExecutionReset     toolExecutionStop = "reset"
	toolExecutionHibernate toolExecutionStop = "hibernate"
)

const toolExecutionDisabledMessage = "Tool execution disabled."

type runPhase int

const (
	runPhaseModel runPhase = iota
	runPhaseTools
	runPhaseCompact
	runPhaseDone
)

type runState struct {
	runID string
	opts  RunOptions

	phase runPhase

	messages []api.Message
	latest   api.ChatResponse

	assistant        api.Message
	pendingToolCalls []api.ToolCall
	canceled         bool

	toolBatch *toolBatchResult

	consecutiveModelErrors int
	toolRounds             int
	maxToolRounds          int
	compactionSkipNotified bool
	// preCompactionWarned marks that the pre-compaction warning was already
	// injected in this run (the message itself in history is the durable mark).
	preCompactionWarned bool

	alarms []*ToolAlarm

	finish runFinish
}

type runFinish struct {
	status         RunStatus
	ignoreCanceled bool
	err            error
	resetContext   string
	hibernateWake  string
}

func (st *runState) finishDone() {
	st.finish = runFinish{status: RunStatusDone}
	st.phase = runPhaseDone
}

func (st *runState) finishDenied() {
	st.finish = runFinish{status: RunStatusDenied}
	st.phase = runPhaseDone
}

// finishReset ends the run normally but tells the caller to wipe the
// conversation and continue with resetContext as the only message.
func (st *runState) finishReset(resetContext string) {
	st.finish = runFinish{status: RunStatusDone, resetContext: resetContext}
	st.phase = runPhaseDone
}

// finishHibernate ends the run normally and tells the caller to quit the TUI
// (freeing VRAM/RAM); wakePrompt is the parsed sleep-note text a detached
// watcher will deliver to the relaunched model as its first message.
func (st *runState) finishHibernate(wakePrompt string) {
	st.finish = runFinish{status: RunStatusDone, hibernateWake: wakePrompt}
	st.phase = runPhaseDone
}

func (st *runState) finishCanceled() {
	st.finish = runFinish{status: RunStatusCanceled, ignoreCanceled: true}
	st.phase = runPhaseDone
}

func (st *runState) finishError(err error) {
	st.finish = runFinish{err: err}
	st.phase = runPhaseDone
}

// Run executes one agent run to completion. A panic anywhere inside the run
// (including inside a tool) is converted into an error and written to the
// crash log instead of killing the process: multi-hour unattended sessions
// must not be lost to a single bad code path. The messages accumulated so far
// are returned so the caller keeps the dialog.
func (s *Session) Run(ctx context.Context, opts RunOptions) (result *RunResult, err error) {
	var st *runState
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		err = newPanicError(r, "agent.run", err)
		// A panic must not force the user to re-type the whole prompt: hand back
		// the messages collected before the failure.
		if st != nil && result == nil {
			result = &RunResult{Messages: st.messages, Latest: st.latest, WorkingDir: s.WorkingDir}
		}
		s.emitPanicError(opts, err)
	}()

	if err := s.validateRun(opts); err != nil {
		return nil, err
	}
	if s.ApprovalState == nil {
		s.ApprovalState = &ApprovalState{}
	}
	runID := uuid.NewString()
	messages, err := s.buildRunMessages(ctx, runID, opts)
	if err != nil {
		return nil, err
	}
	activatedSkill, err := s.activateSkill(ctx, runID, opts)
	if err != nil {
		s.emit(newErrorEvent(newEventMetadata(runID, opts), err.Error()))
		return nil, err
	}
	if len(activatedSkill) > 0 {
		messages = append(messages, activatedSkill...)
		if err := s.checkPreflightPromptBudget(opts, messages); err != nil {
			s.emit(newErrorEvent(newEventMetadata(runID, opts), err.Error()))
			return nil, err
		}
	}

	st = &runState{
		runID:         runID,
		opts:          opts,
		phase:         runPhaseModel,
		messages:      messages,
		maxToolRounds: resolvedMaxToolRounds(opts.Model, opts.MaxToolRounds),
	}

	// Continuous dialog log: record every message before it can be replaced by
	// compaction, so at any pre-compaction moment the full dialog is on disk.
	if dl := s.ensureDialogLog(); dl != nil {
		dl.Append(st.messages)
	}
	for {
		switch st.phase {
		case runPhaseModel:
			if err := s.runModelStep(ctx, st); err != nil {
				return nil, err
			}
		case runPhaseTools:
			if err := s.runToolStep(ctx, st); err != nil {
				return nil, err
			}
		case runPhaseCompact:
			if err := s.runCompactionStep(ctx, st); err != nil {
				return nil, err
			}
		case runPhaseDone:
			return s.finishRun(ctx, st)
		}
	}
}

// validateRun checks the preconditions for a run.
func (s *Session) validateRun(opts RunOptions) error {
	if s == nil {
		return errors.New("nil session")
	}
	if s.Client == nil {
		return errors.New("agent session requires a chat client")
	}
	if opts.Model == "" {
		return errors.New("agent session requires a model")
	}
	return nil
}

// buildRunMessages sanitizes the provided message history, runs the preflight
// prompt-budget check, and returns the initial message list for the run. It
// emits an EventError and returns it if the preflight check fails.
func (s *Session) buildRunMessages(ctx context.Context, runID string, opts RunOptions) ([]api.Message, error) {
	messages := make([]api.Message, 0, len(opts.Messages)+len(opts.NewMessages))
	for _, msg := range opts.Messages {
		messages = append(messages, sanitizeMessageForRun(msg))
	}
	for _, msg := range opts.NewMessages {
		msg = sanitizeMessageForRun(msg)
		messages = append(messages, msg)
	}

	if err := s.checkPreflightPromptBudget(opts, messages); err != nil {
		s.emit(newErrorEvent(newEventMetadata(runID, opts), err.Error()))
		return nil, err
	}
	return messages, nil
}

func (s *Session) runModelStep(ctx context.Context, st *runState) error {
	opts := st.opts
	meta := newEventMetadata(st.runID, opts)

	assistant, pendingToolCalls, canceled, err := s.chatRound(ctx, st.runID, opts, st.messages, &st.latest)
	if err != nil {
		var statusErr api.StatusError
		if errors.As(err, &statusErr) && statusErr.StatusCode >= 500 && st.consecutiveModelErrors < 2 {
			st.consecutiveModelErrors++
			st.messages = append(st.messages, api.Message{
				Role:    "user",
				Content: fmt.Sprintf("Your previous response caused an error: %s\n\nPlease try again with a valid response.", statusErr.ErrorMessage),
			})
			return nil
		}
		s.emit(newErrorEvent(meta, err.Error()))
		return err
	}
	st.consecutiveModelErrors = 0
	st.assistant = assistant
	st.pendingToolCalls = pendingToolCalls
	st.canceled = canceled

	if !messageEmpty(assistant) {
		st.messages = append(st.messages, assistant)
	}

	if len(pendingToolCalls) == 0 {
		st.toolBatch = nil
		st.phase = runPhaseCompact
		return nil
	}

	if canceled {
		skipped, skipErr := s.skipToolCalls(ctx, st.runID, opts, pendingToolCalls, "Tool execution skipped because the run was canceled.")
		if skipErr != nil {
			s.emit(newErrorEvent(meta, skipErr.Error()))
			return skipErr
		}
		st.messages = append(st.messages, skipped...)
		st.finishCanceled()
		return nil
	}

	if s.DisableTools {
		batch, skipErr := s.disabledToolCalls(ctx, st.runID, opts, st.messages, pendingToolCalls)
		if skipErr != nil {
			s.emit(newErrorEvent(meta, skipErr.Error()))
			return skipErr
		}
		st.messages = append(st.messages, batch.messages...)
		st.toolBatch = &batch
		st.phase = runPhaseCompact
		return nil
	}

	if s.Tools == nil {
		st.finishDone()
		return nil
	}

	if st.maxToolRounds >= 0 && st.toolRounds >= st.maxToolRounds {
		content := fmt.Sprintf("Tool execution skipped because the max tool-round limit of %d was reached. Send another message to continue.", st.maxToolRounds)
		toolMessages, skipErr := s.skipToolCalls(ctx, st.runID, opts, pendingToolCalls, content)
		if skipErr != nil {
			s.emit(newErrorEvent(meta, skipErr.Error()))
			return skipErr
		}
		st.messages = append(st.messages, toolMessages...)
		err := fmt.Errorf("tool round limit reached after %d rounds; send another message to continue", st.maxToolRounds)
		s.emit(newErrorEvent(meta, err.Error()))
		st.finishError(err)
		return nil
	}

	st.phase = runPhaseTools
	return nil
}

func (s *Session) runToolStep(ctx context.Context, st *runState) error {
	// Image flood guard: prune old image attachments before the tool round so
	// executeToolCalls estimates and appends against a bounded history. The
	// newest images are attached right after this step.
	st.messages = s.pruneRunHistoryImages(st.opts, st.messages)
	st.messages = s.pruneRunHistoryVideos(st.messages)

	batch, err := s.executeToolCalls(ctx, st.runID, st.opts, st.messages, st.pendingToolCalls)
	if err != nil {
		s.emit(newErrorEvent(newEventMetadata(st.runID, st.opts), err.Error()))
		return err
	}

	st.messages = append(st.messages, batch.messages...)
	// Image flood guard (bounded growth): prune again right after the batch so
	// st.messages never carries more than maxHistoryImages image messages, even
	// if compaction is skipped or fails later in this round. The newest images
	// (this batch) are always kept.
	st.messages = s.pruneRunHistoryImages(st.opts, st.messages)
	st.messages = s.pruneRunHistoryVideos(st.messages)
	st.alarms = append(st.alarms, batch.alarms...)
	st.toolBatch = &batch
	st.phase = runPhaseCompact
	return nil
}

func (s *Session) runCompactionStep(ctx context.Context, st *runState) error {
	opts := st.opts
	meta := newEventMetadata(st.runID, opts)
	var err error
	keepLast := 0
	if st.toolBatch != nil {
		keepLast = len(st.toolBatch.messages) + 1 // assistant tool_call msg + tool responses
	}
	// A fully omitted tool result means the model got a stub instead of the
	// output it asked for. Compact right away (keeping this tool batch), so the
	// next round starts from a summary instead of from blind stubs.
	forced := CompactionTrigger("")
	if st.toolBatch != nil && len(st.toolBatch.overflows) > 0 {
		forced = CompactionTriggerToolOutput
	}
	var warnSent bool
	// Terminal stops (reset via new_context, hibernate) end the run without
	// compaction: the dialog is about to be wiped or hibernated, so compacting
	// it first would be wasted work — and would let a due compaction beat the
	// model's new_context call to the punch.
	if st.toolBatch != nil {
		switch st.toolBatch.stop {
		case toolExecutionReset:
			st.finishReset(st.toolBatch.resetContext)
			return nil
		case toolExecutionHibernate:
			st.finishHibernate(st.toolBatch.hibernateWake)
			return nil
		}
	}
	st.messages, st.compactionSkipNotified, warnSent, err = s.maybeCompact(ctx, st.runID, opts, st.messages, st.latest, keepLast, st.compactionSkipNotified, forced, st.preCompactionWarned)
	if err != nil {
		s.emit(newErrorEvent(meta, err.Error()))
		st.finishError(err)
		return nil
	}

	if st.toolBatch == nil {
		// No tool batch this round. If the pre-compaction warning was just
		// injected, hand control back to the model so it can act on the
		// warning (save to disk, call new_context) before the hard compaction
		// fires. Guard against an infinite warning loop: only one extra round
		// per compaction episode (the durable marker in history blocks re-warns).
		if warnSent && !st.preCompactionWarned {
			st.preCompactionWarned = true
			st.phase = runPhaseModel
			return nil
		}
		if st.canceled {
			st.finishCanceled()
		} else {
			st.finishDone()
		}
		return nil
	}

	switch st.toolBatch.stop {
	case toolExecutionDenied:
		st.finishDenied()
	case toolExecutionCanceled:
		st.finishCanceled()
	case toolExecutionReset:
		st.finishReset(st.toolBatch.resetContext)
	case toolExecutionHibernate:
		st.finishHibernate(st.toolBatch.hibernateWake)
	default:
		st.toolRounds++
		st.assistant = api.Message{}
		st.pendingToolCalls = nil
		st.toolBatch = nil
		st.phase = runPhaseModel
	}
	return nil
}

func (s *Session) finishRun(ctx context.Context, st *runState) (*RunResult, error) {
	if st.finish.status != "" {
		event := newRunFinished(newEventMetadata(st.runID, st.opts), st.finish.status)
		var err error
		if st.finish.ignoreCanceled {
			err = s.emitIgnoringCanceled(ctx, event)
		} else {
			err = s.emit(event)
		}
		if err != nil {
			return nil, err
		}
	}
	return &RunResult{Messages: st.messages, Latest: st.latest, WorkingDir: s.WorkingDir, ResetContext: st.finish.resetContext, Alarms: st.alarms, HibernateWakePrompt: st.finish.hibernateWake}, st.finish.err
}

func (s *Session) chatRound(ctx context.Context, runID string, opts RunOptions, messages []api.Message, latest *api.ChatResponse) (api.Message, []api.ToolCall, bool, error) {
	meta := newEventMetadata(runID, opts)
	var tools api.Tools
	if !s.DisableTools {
		tools = s.availableTools()
	}
	req := buildChatRequest(opts, messages, tools)

	assistant := api.Message{Role: "assistant"}
	var pendingToolCalls []api.ToolCall

	// Announce the round-trip BEFORE sending: multimodal prefill can keep the
	// connection silent for minutes; clients need this to show "waiting".
	if err := s.emit(Event{Type: EventModelRequestStarted, RunID: meta.runID, ChatID: meta.chatID, Model: meta.model}); err != nil {
		return assistant, pendingToolCalls, false, err
	}
	err := s.Client.Chat(ctx, &req, func(response api.ChatResponse) error {
		if response.Message.Role != "" {
			assistant.Role = response.Message.Role
		}

		if messageEmpty(response.Message) {
			*latest = response
			return nil
		}

		if response.Message.Thinking != "" {
			assistant.Thinking += response.Message.Thinking
			if err := s.emit(newThinkingDelta(meta, response.Message.Thinking)); err != nil {
				return err
			}
		}

		if response.Message.Content != "" {
			assistant.Content += response.Message.Content
			if err := s.emit(newMessageDelta(meta, response.Message.Content)); err != nil {
				return err
			}
		}

		if len(response.Message.ToolCalls) > 0 {
			// Intermediate chunks re-send the same calls with more arguments
			// accumulated: merge by ID and only emit detection for new calls,
			// so clients see write/edit start before arg streaming finishes.
			var fresh []api.ToolCall
			assistant.ToolCalls, fresh = upsertToolCalls(assistant.ToolCalls, response.Message.ToolCalls)
			pendingToolCalls, _ = upsertToolCalls(pendingToolCalls, response.Message.ToolCalls)
			if len(fresh) > 0 {
				if err := s.emit(newToolCallDetected(meta, fresh)); err != nil {
					return err
				}
			}
		}

		*latest = response
		return nil
	})
	if err != nil {
		if isContextCanceledError(ctx, err) {
			return assistant, pendingToolCalls, true, nil
		}
		return assistant, pendingToolCalls, false, err
	}

	return assistant, pendingToolCalls, false, nil
}

func buildChatRequest(opts RunOptions, messages []api.Message, tools api.Tools) api.ChatRequest {
	requestMessages := sanitizeMessagesForRequest(messages)
	requestMessages = ensureRealUserMessage(requestMessages)
	if strings.TrimSpace(opts.SystemPrompt) != "" {
		withSystem := make([]api.Message, 0, len(requestMessages)+1)
		withSystem = append(withSystem, api.Message{Role: "system", Content: opts.SystemPrompt})
		requestMessages = append(withSystem, requestMessages...)
	}

	format := opts.Format
	if format == "json" {
		format = `"` + format + `"`
	}

	req := api.ChatRequest{
		Model:    opts.Model,
		Messages: requestMessages,
		Format:   json.RawMessage(format),
		Options:  opts.Options,
		Think:    opts.Think,
	}
	if opts.KeepAlive != nil {
		req.KeepAlive = opts.KeepAlive
	}
	if len(tools) > 0 {
		req.Tools = tools
	}
	return req
}

func (s *Session) executeToolCalls(ctx context.Context, runID string, opts RunOptions, messages []api.Message, calls []api.ToolCall) (toolBatchResult, error) {
	meta := newEventMetadata(runID, opts)
	batch := toolBatchResult{
		messages: make([]api.Message, 0, len(calls)),
	}
	// Pre-compute the full-history token estimate once per batch instead of
	// re-marshaling the entire history for each tool call. Per-call deltas
	// (tool messages already appended this batch) are tracked in batchTokens
	// and added to historyTokens for a lightweight running total.
	historyTokens := s.estimateRunPromptTokens(opts, messages)
	batchTokens := 0

	type plannedToolCall struct {
		call       api.ToolCall
		tool       Tool
		toolName   string
		args       map[string]any
		workingDir string
	}
	plans := make([]plannedToolCall, 0, len(calls))
	batchWorkingDir := s.currentWorkingDir()
	approvalReq := ApprovalRequest{WorkingDir: batchWorkingDir}
	for _, call := range calls {
		toolName := call.Function.Name
		args := call.Function.Arguments.ToMap()
		tool, ok := s.Tools.Get(toolName)
		plans = append(plans, plannedToolCall{
			call:       call,
			tool:       tool,
			toolName:   toolName,
			args:       args,
			workingDir: batchWorkingDir,
		})
		if ok && s.needsApproval(tool, toolName, args) {
			approvalReq.AddToolCall(call.ID, toolName, toolApprovalScope(tool, toolName, args), args)
		}
	}

	if len(approvalReq.Calls) > 0 {
		approvalResult, err := s.authorizeToolCalls(ctx, approvalReq)
		if err != nil {
			if ctx.Err() != nil {
				skipped, skipErr := s.skipToolCalls(ctx, runID, opts, calls, "Tool execution skipped because the run was canceled.")
				if skipErr != nil {
					return toolBatchResult{}, skipErr
				}
				batch.messages = append(batch.messages, skipped...)
				batch.stop = toolExecutionCanceled
				return batch, nil
			}
			return toolBatchResult{}, err
		}
		if !approvalResult.Allow {
			content := approvalResult.Reason
			if content == "" {
				content = "Tool execution denied."
			}
			for _, plan := range plans {
				msg := s.toolMessageForContext(plan.toolName, plan.call.ID, content, opts, historyTokens+batchTokens)
				batch.messages = append(batch.messages, msg)
				batchTokens += estimateMessagesTokens([]api.Message{msg})
				deniedContent := msg.Content
				if emitErr := s.emit(newToolFinished(meta, "denied", plan.call.ID, plan.toolName, "", plan.args, deniedContent, deniedContent)); emitErr != nil {
					return toolBatchResult{}, emitErr
				}
			}
			batch.stop = toolExecutionDenied
			return batch, nil
		}
	}

	for i, plan := range plans {
		call := plan.call
		toolName := plan.toolName
		args := plan.args
		if ctx.Err() != nil {
			skipped, skipErr := s.skipToolCalls(ctx, runID, opts, calls[i:], "Tool execution skipped because the run was canceled.")
			if skipErr != nil {
				return toolBatchResult{}, skipErr
			}
			batch.messages = append(batch.messages, skipped...)
			batch.stop = toolExecutionCanceled
			return batch, nil
		}
		if plan.tool == nil {
			content := fmt.Sprintf("Error: unknown tool: %s", toolName)
			msg := s.toolMessageForContext(toolName, call.ID, content, opts, historyTokens+batchTokens)
			batch.messages = append(batch.messages, msg)
			batchTokens += estimateMessagesTokens([]api.Message{msg})
			content = msg.Content
			if toolOutputFullyOmitted(content) {
				batch.overflows = append(batch.overflows, toolOutputOverflow{toolName: toolName, toolCallID: call.ID, content: fmt.Sprintf("Error: unknown tool: %s", toolName)})
			}
			if emitErr := s.emit(newToolFinished(meta, "failed", call.ID, toolName, "", args, content, fmt.Sprintf("unknown tool: %s", toolName))); emitErr != nil {
				return toolBatchResult{}, emitErr
			}
			continue
		}

		if err := s.emit(newToolStarted(meta, call.ID, toolName, plan.workingDir, args)); err != nil {
			return toolBatchResult{}, err
		}

		result, err := s.Tools.Execute(ctx, ToolContext{WorkingDir: plan.workingDir, Model: opts.Model}, call)
		if err != nil {
			rawContent := fmt.Sprintf("Error: %v", err)
			msg := s.toolMessageForContext(toolName, call.ID, rawContent, opts, historyTokens+batchTokens)
			batch.messages = append(batch.messages, msg)
			batchTokens += estimateMessagesTokens([]api.Message{msg})
			content := msg.Content
			if toolOutputFullyOmitted(content) {
				batch.overflows = append(batch.overflows, toolOutputOverflow{toolName: toolName, toolCallID: call.ID, content: rawContent})
			}
			if emitErr := s.emitIgnoringCanceled(ctx, newToolFinished(meta, "failed", call.ID, toolName, "", args, content, err.Error())); emitErr != nil {
				return toolBatchResult{}, emitErr
			}
			if ctx.Err() != nil {
				skipped, skipErr := s.skipToolCalls(ctx, runID, opts, calls[i+1:], "Tool execution skipped because the run was canceled.")
				if skipErr != nil {
					return toolBatchResult{}, skipErr
				}
				batch.messages = append(batch.messages, skipped...)
				batch.stop = toolExecutionCanceled
				return batch, nil
			}
			continue
		}

		eventWorkingDir := plan.workingDir
		if s.applyToolWorkingDir(result.WorkingDir) {
			eventWorkingDir = s.WorkingDir
		}
		rawContent := result.Content

		msg := s.toolMessageForContext(toolName, call.ID, rawContent, opts, historyTokens+batchTokens)
		batch.messages = append(batch.messages, msg)
		batchTokens += estimateMessagesTokens([]api.Message{msg})
		content := msg.Content

		if len(result.Images) > 0 {
			imgMsg := api.Message{
				Role:    "user",
				Content: fmt.Sprintf("[image attached]"),
				Images:  result.Images,
			}
			batch.messages = append(batch.messages, imgMsg)
			batchTokens += estimateMessagesTokens([]api.Message{imgMsg})
		}
		if len(result.Videos) > 0 {
			vidMsg := api.Message{
				Role:    "user",
				Content: fmt.Sprintf("[video attached]"),
				Videos:  result.Videos,
			}
			batch.messages = append(batch.messages, vidMsg)
			batchTokens += estimateMessagesTokens([]api.Message{vidMsg})
		}

		if toolOutputFullyOmitted(content) {
			batch.overflows = append(batch.overflows, toolOutputOverflow{toolName: toolName, toolCallID: call.ID, content: rawContent})
		}
		if err := s.emitIgnoringCanceled(ctx, newToolFinished(meta, "done", call.ID, toolName, eventWorkingDir, args, content, "")); err != nil {
			return toolBatchResult{}, err
		}
		if result.Alarm != nil {
			// Alarm is non-terminal: schedule the delayed self-message and keep going.
			batch.alarms = append(batch.alarms, result.Alarm)
		}
		if result.ResetContext != "" {
			// A reset tool ends the whole run: the caller wipes the dialog and
			// starts over with the requested message. Later calls of this batch
			// would be answers to a context that no longer exists.
			batch.resetContext = result.ResetContext
			batch.stop = toolExecutionReset
			return batch, nil
		}
		if result.Hibernate != nil {
			// A hibernate tool ends the run too: the caller quits the TUI and a
			// detached watcher relaunches the model later with the wake prompt.
			// Later calls of this batch would run against a session that is gone.
			batch.hibernateWake = result.Hibernate.WakePrompt
			batch.stop = toolExecutionHibernate
			return batch, nil
		}
		if ctx.Err() != nil {
			skipped, skipErr := s.skipToolCalls(ctx, runID, opts, calls[i+1:], "Tool execution skipped because the run was canceled.")
			if skipErr != nil {
				return toolBatchResult{}, skipErr
			}
			batch.messages = append(batch.messages, skipped...)
			batch.stop = toolExecutionCanceled
			return batch, nil
		}
	}
	return batch, nil
}

func (s *Session) disabledToolCalls(ctx context.Context, runID string, opts RunOptions, messages []api.Message, calls []api.ToolCall) (toolBatchResult, error) {
	meta := newEventMetadata(runID, opts)
	batch := toolBatchResult{
		messages: make([]api.Message, 0, len(calls)),
	}
	historyTokens := s.estimateRunPromptTokens(opts, messages)
	batchTokens := 0
	for _, call := range calls {
		toolName := call.Function.Name
		args := call.Function.Arguments.ToMap()
		msg := s.toolMessageForContext(toolName, call.ID, toolExecutionDisabledMessage, opts, historyTokens+batchTokens)
		batch.messages = append(batch.messages, msg)
		batchTokens += estimateMessagesTokens([]api.Message{msg})
		if emitErr := s.emitIgnoringCanceled(ctx, newToolFinished(meta, "disabled", call.ID, toolName, "", args, msg.Content, msg.Content)); emitErr != nil {
			return toolBatchResult{}, emitErr
		}
	}
	return batch, nil
}

func (s *Session) skipToolCalls(ctx context.Context, runID string, opts RunOptions, calls []api.ToolCall, content string) ([]api.Message, error) {
	meta := newEventMetadata(runID, opts)
	toolMessages := make([]api.Message, 0, len(calls))
	for _, call := range calls {
		toolName := call.Function.Name
		args := call.Function.Arguments.ToMap()
		msg := toolMessage(toolName, call.ID, content)
		toolMessages = append(toolMessages, msg)
		if emitErr := s.emitIgnoringCanceled(ctx, newToolFinished(meta, "skipped", call.ID, toolName, "", args, msg.Content, msg.Content)); emitErr != nil {
			return nil, emitErr
		}
	}
	return toolMessages, nil
}

func (s *Session) currentWorkingDir() string {
	if s.WorkingDir != "" {
		return s.WorkingDir
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	s.WorkingDir = wd
	return s.WorkingDir
}

func (s *Session) applyToolWorkingDir(next string) bool {
	next = strings.TrimSpace(next)
	if next == "" {
		return false
	}
	current := s.currentWorkingDir()
	nextAbs, err := canonicalSessionPath(next)
	if err != nil {
		return false
	}
	if current == nextAbs {
		return false
	}
	s.WorkingDir = nextAbs
	return true
}

func canonicalSessionPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved, nil
	}
	return abs, nil
}

func isContextCanceledError(ctx context.Context, err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return true
	}
	return ctx != nil && errors.Is(ctx.Err(), context.Canceled) && strings.Contains(err.Error(), "context canceled")
}

// ensureDialogLog lazily creates the continuous JSONL dialog log for this
// session, gated by the global /debug-dialog toggle (default off;
// independent from /predsave-compaction).
func (s *Session) ensureDialogLog() *dialogLogger {
	s.dialogMu.Lock()
	defer s.dialogMu.Unlock()
	if s.dialogLog != nil {
		return s.dialogLog
	}
	if !config.DebugDialogEnabled() {
		return nil
	}
	dl, err := newDialogLogger()
	if err != nil {
		slog.Debug("dialog log: create failed", "err", err)
		return nil
	}
	s.dialogLog = dl
	return s.dialogLog
}

// maybeCompact reports whether a compaction is due and runs it. Besides the
// forced and threshold triggers it may inject the pre-compaction warning
// (preCompactionWarningMessage) into the dialog when the prompt crosses
// threshold−margin: the warning is a real user message the model sees and can
// act on (save knowledge to disk, call new_context) before the hard compaction
// fires. warnSent reports whether the warning was injected in this call.
func (s *Session) maybeCompact(ctx context.Context, runID string, opts RunOptions, messages []api.Message, latest api.ChatResponse, keepLastCount int, skipNotified bool, forced CompactionTrigger, warnSent bool) ([]api.Message, bool, bool, error) {
	if s.Compactor == nil || opts.DisableAutoCompaction {
		return messages, skipNotified, warnSent, nil
	}
	// Pre-compaction warning window: warn the model once, with a token margin
	// of headroom before the hard compaction threshold, so it has real room to
	// hand its context over via new_context instead of being compacted blind.
	if forced == "" && !warnSent && !s.preCompactionWarningSent(messages) {
		if s.preCompactionWarningDue(opts, messages, latest) {
			return append(messages, preCompactionWarningMessage(s.newContextToolAvailable())), skipNotified, true, nil
		}
	}
	req := s.compactionRequest(runID, opts, messages, latest)
	if keepLastCount > 0 {
		v := keepLastCount
		req.KeepLastCount = &v
	}
	if forced != "" {
		// A tool result exceeded the budget and was elided: compaction must run
		// now, otherwise the model keeps working with "output omitted" stubs.
		req.Force = true
	}
	trigger := s.autoCompactionTrigger(req)
	if forced != "" {
		trigger = forced
	}
	if trigger != "" {
		// Пресейв: глобальный сейв JSON диалога перед компакцией (/predsave-compaction).
		PredsaveDialogBeforeCompaction(req.Model, req.SystemPrompt, req.Messages)
		s.emitCompactionStarted(runID, opts, trigger)
	}
	result, err := s.Compactor.MaybeCompact(ctx, req)
	if err != nil {
		if result.Due && !skipNotified {
			if trigger == "" {
				trigger = CompactionTriggerError
			}
			s.emitCompactionSkipped(runID, opts, trigger, result.Reason)
			skipNotified = true
		}
		return messages, skipNotified, warnSent, nil
	}
	if !result.Compacted {
		if result.Due && !skipNotified {
			if trigger == "" {
				trigger = CompactionTriggerDue
			}
			s.emitCompactionSkipped(runID, opts, trigger, result.Reason)
			skipNotified = true
		}
		return messages, skipNotified, warnSent, nil
	}
	s.emitCompacted(runID, opts, result.Messages, trigger, result.Summary)
	if err := s.checkPostCompactionPromptBudget(opts, result.Messages); err != nil {
		return result.Messages, skipNotified, warnSent, err
	}
	return result.Messages, skipNotified, warnSent, nil
}

func (s *Session) compactionRequest(runID string, opts RunOptions, messages []api.Message, latest api.ChatResponse) CompactionRequest {
	meta := newEventMetadata(runID, opts)
	return CompactionRequest{
		ChatID:       opts.ChatID,
		Model:        opts.Model,
		SystemPrompt: opts.SystemPrompt,
		Messages:     messages,
		Tools:        s.availableTools(),
		Format:       opts.Format,
		Latest:       latest,
		Options:      opts.Options,
		KeepAlive:    opts.KeepAlive,
		Think:        opts.Think,
		ContinueTask: true,
		Progress: func(progress CompactionProgress) {
			_ = s.emit(newCompactionProgress(meta, progress.Tokens))
		},
	}
}

func (s *Session) emitCompactionStarted(runID string, opts RunOptions, trigger CompactionTrigger) {
	_ = s.emit(newCompactionStarted(newEventMetadata(runID, opts), trigger))
}

// newContextToolAvailable reports whether the new_context tool is registered
// and the OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT toggle is on. It gates only
// the tool offer inside the pre-compaction warning; the warning itself is
// delivered to the model either way.
func (s *Session) newContextToolAvailable() bool {
	if s == nil || !envconfig.ToolEnabled("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT") {
		return false
	}
	if s.Tools == nil {
		return false
	}
	_, ok := s.Tools.Get("new_context")
	return ok
}

// preCompactionWarningSent reports whether the warning message is already in
// the dialog: the warning is injected at most once per episode (until the next
// compaction or context reset wipes the history).
func (s *Session) preCompactionWarningSent(messages []api.Message) bool {
	for _, msg := range messages {
		if isPreCompactionWarning(msg) {
			return true
		}
	}
	return false
}

// preCompactionWarningDue reports whether the prompt has crossed the warning
// line: the compaction threshold minus the headroom margin. This guarantees a
// real lag between the warning and the forced compaction — the model gets the
// warning with roughly preCompactionWarningMargin tokens of budget left.
func (s *Session) preCompactionWarningDue(opts RunOptions, messages []api.Message, latest api.ChatResponse) bool {
	threshold := s.compactionThresholdTokens(opts)
	margin := preCompactionWarningMargin(s.contextWindowTokens(opts))
	if threshold <= margin {
		return false
	}
	warningLine := threshold - margin
	if latest.PromptEvalCount >= warningLine {
		return true
	}
	return s.estimateRunPromptTokens(opts, messages) >= warningLine
}

func (s *Session) emitCompactionSkipped(runID string, opts RunOptions, trigger CompactionTrigger, reason string) {
	_ = s.emit(newCompactionSkipped(newEventMetadata(runID, opts), trigger, CompactionSkippedMessage(reason)))
}

func (s *Session) emitCompacted(runID string, opts RunOptions, messages []api.Message, trigger CompactionTrigger, summary string) {
	_ = s.emit(newCompacted(newEventMetadata(runID, opts), messages, trigger, summary))
}

func (s *Session) autoCompactionTrigger(req CompactionRequest) CompactionTrigger {
	if s.Compactor == nil {
		return ""
	}
	trigger, should := s.Compactor.ShouldCompact(req)
	if should {
		return CompactionTrigger(trigger)
	}
	return ""
}

func CompactionSkippedMessage(reason string) string {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "compaction could not run"
	}
	return reason
}

func resolvedMaxToolRounds(model string, value int) int {
	if value != 0 {
		return value
	}
	if modelref.HasExplicitCloudSource(model) {
		return -1
	}
	return defaultMaxToolRounds
}

// toolMessageWithBudget sizes a tool result message to fit within a token
// budget (compaction threshold or context window). baseTokens is the
// pre-computed estimate of everything before this message; budgetTokens is
// the ceiling. If the message already fits, it is returned with only the
// small-context rune cap applied.
func (s *Session) toolMessageWithBudget(toolName, toolCallID, content string, opts RunOptions, baseTokens, budgetTokens int) api.Message {
	maxRunes := maxToolResultRunes
	if limit := smallContextToolResultLimitRunes(s.contextWindowTokens(opts)); limit > 0 {
		maxRunes = min(maxRunes, limit)
	}

	if budgetTokens <= 0 {
		return toolMessageWithLimit(toolName, toolCallID, content, maxRunes)
	}

	msg := toolMessageWithLimit(toolName, toolCallID, content, maxRunes)
	projectedTokens := baseTokens + estimateMessagesTokens([]api.Message{msg})
	if projectedTokens < budgetTokens {
		return msg
	}

	overheadTokens := estimateMessagesTokens([]api.Message{{
		Role:       "tool",
		ToolName:   toolName,
		ToolCallID: toolCallID,
	}})
	// Keep oversized tool output below the budget before it is appended to
	// history. This is especially important for <=8k contexts: the next step
	// must still have enough room to compact and continue the same user
	// request instead of asking the user to prompt again.
	availableRunes := (budgetTokens - baseTokens - overheadTokens - toolTruncationMarkerReserveTokens) * 4
	maxRunes = min(maxRunes, max(0, availableRunes))

	// Nothing fits: the model would get a bare "output omitted" stub and work
	// blind. Spill the full output to disk and leave a pointer instead, so the
	// model can still fetch what it needs with `read`.
	if maxRunes <= 0 {
		msg.Content = omittedToolResultWithPointer(toolName, content)
		return msg
	}

	msg.Content = truncateToolResultContentTo(content, maxRunes)
	if toolOutputFullyOmitted(msg.Content) {
		msg.Content = omittedToolResultWithPointer(toolName, content, msg.Content)
	}
	return msg
}

// omittedToolResultWithPointer builds the tool message content used when the
// budget leaves no room for the real output. The full text is spilled to a
// file and the model is told the path, so a run that hits the wall can still
// recover instead of operating on a contentless stub.
func omittedToolResultWithPointer(toolName, content string, fallback ...string) string {
	stub := ""
	if len(fallback) > 0 {
		stub = fallback[0]
	} else {
		stub = Truncate(content, TruncateConfig{
			MaxRunes:           0,
			FullOmissionPrefix: toolOutputFullOmissionPrefix,
			Hint:               toolOutputTruncationHint,
		})
	}
	path := spillPathFor(toolName, content)
	if path == "" {
		return stub
	}
	return fmt.Sprintf("%s\n\nFull output (%d chars) saved at: %s — use the file tool `read` on that path "+
		"with a start/end line range to fetch only the lines you need.", stub, len([]rune(content)), path)
}

// spillPathFor writes content to the spill directory and returns the path. It
// returns "" when the content cannot be persisted.
func spillPathFor(toolName, content string) string {
	if len([]rune(content)) == 0 {
		return ""
	}
	_, path := spillToFile(toolName, content)
	return path
}

func (s *Session) toolMessageForContext(toolName, toolCallID, content string, opts RunOptions, baseTokens int) api.Message {
	return s.toolMessageWithBudget(toolName, toolCallID, content, opts, baseTokens, s.compactionThresholdTokens(opts))
}

func (s *Session) toolMessageForPostCompactionContext(toolName, toolCallID, content string, opts RunOptions, baseTokens int) api.Message {
	return s.toolMessageWithBudget(toolName, toolCallID, content, opts, baseTokens, s.contextWindowTokens(opts))
}

func toolMessageWithLimit(toolName, toolCallID, content string, maxRunes int) api.Message {
	// Spillover: large outputs go to a file; context gets preview + pointer.
	content = spillToolResult(toolName, content)
	return api.Message{
		Role:       "tool",
		Content:    truncateToolResultContentTo(content, maxRunes),
		ToolName:   toolName,
		ToolCallID: toolCallID,
	}
}

func smallContextToolResultLimitRunes(contextWindow int) int {
	switch {
	case contextWindow > 0 && contextWindow <= tinyContextToolResultTokenWindow:
		return tinyContextToolResultRunes
	case contextWindow > 0 && contextWindow <= smallContextToolResultTokenWindow:
		return smallContextToolResultRunes
	default:
		return 0
	}
}

func (s *Session) availableTools() api.Tools {
	if s == nil || s.Tools == nil {
		return nil
	}
	return s.Tools.Tools()
}

func (s *Session) compactionThresholdTokens(opts RunOptions) int {
	contextWindow := s.contextWindowTokens(opts)
	if s.Compactor != nil {
		if fraction := s.Compactor.ThresholdForContext(contextWindow); fraction > 0 {
			return int(float64(contextWindow) * fraction)
		}
	}
	// Compactors that do not resolve tiers themselves (test fakes, custom
	// implementations) fall back to the default tier for this window.
	return effectiveCompactionThresholdTokens(contextWindow, ResolveEffectiveThreshold(contextWindow, 0))
}

func (s *Session) contextWindowTokens(opts RunOptions) int {
	if s.Compactor == nil {
		return 0
	}
	return s.Compactor.ContextWindowTokens(opts.Options)
}

func toolMessage(toolName, toolCallID, content string) api.Message {
	return toolMessageWithLimit(toolName, toolCallID, content, maxToolResultRunes)
}

func sanitizeMessageForRun(msg api.Message) api.Message {
	if msg.Role == "tool" {
		msg.Content = truncateToolResultContent(msg.Content)
	}
	return msg
}

// defaultMaxHistoryImages is how many image-bearing messages the run history
// keeps their images. Older ones are replaced with a text marker (images stay
// on disk; the model can re-view them). Bounds per-step upload size and, more
// importantly, prevents llama.cpp mtmd from re-encoding every historical
// image after a cache miss (17-minute stalls, incident 2026-12-09).
const defaultMaxHistoryImages = 8

// droppedImageMarker is appended to the content of an image message whose
// images were pruned out of the history.
const droppedImageMarker = "[image removed from history]"

// maxHistoryImages resolves the image-history cap via the envconfig registry
// (user env file > process env > /etc/ollama/env; default 8, 0 disables).
func maxHistoryImages() int {
	if n := uint(envconfig.MaxHistoryImages()); n <= math.MaxInt32 {
		return int(n)
	}
	return defaultMaxHistoryImages
}

// pruneRunHistoryVideos keeps only the newest video-bearing message: earlier
// ones lose their Videos and get a '[video removed from history]' marker.
// A video clip is far heavier than an image, so keeping more than one in
// context re-encodes the whole clip on every cache miss.
func (s *Session) pruneRunHistoryVideos(messages []api.Message) []api.Message {
	idx := make([]int, 0)
	for i, msg := range messages {
		if len(msg.Videos) > 0 {
			idx = append(idx, i)
		}
	}
	if len(idx) <= 1 {
		return messages
	}
	out := make([]api.Message, len(messages))
	copy(out, messages)
	for _, i := range idx[:len(idx)-1] {
		msg := out[i]
		msg.Videos = nil
		if !strings.Contains(msg.Content, "[video removed from history]") {
			if strings.TrimSpace(msg.Content) == "" {
				msg.Content = "[video removed from history]"
			} else if msg.Role != "tool" && !strings.HasSuffix(msg.Content, "\n") {
				msg.Content += "\n[video removed from history]"
			}
		}
		out[i] = msg
	}
	return out
}

// pruneRunHistoryImages keeps images only on the newest maxHistoryImages()
// image-bearing messages; older ones get Images=nil plus a text marker. It is
// cheap and allocation-free when nothing overflows, so it can run every tool
// round. opts.ContextWindowTokens / num_ctx do not affect this: the cap counts
// images, not tokens.
func (s *Session) pruneRunHistoryImages(opts RunOptions, messages []api.Message) []api.Message {
	limit := maxHistoryImages()
	if limit <= 0 || len(messages) == 0 {
		return messages
	}
	imageIdx := make([]int, 0)
	for i, msg := range messages {
		if len(msg.Images) > 0 {
			imageIdx = append(imageIdx, i)
		}
	}
	if len(imageIdx) <= limit {
		return messages
	}
	dropCount := len(imageIdx) - limit
	out := make([]api.Message, len(messages))
	copy(out, messages)
	for _, i := range imageIdx[:dropCount] {
		msg := out[i]
		msg.Images = nil
		if !strings.Contains(msg.Content, droppedImageMarker) {
			marker := droppedImageMarker
			if strings.TrimSpace(msg.Content) == "" {
				msg.Content = marker
			} else if msg.Role != "tool" && !strings.HasSuffix(msg.Content, "\n") {
				msg.Content += "\n"
			}
			if msg.Role != "tool" {
				msg.Content += marker
			}
		}
		out[i] = msg
		slog.Info("image flood guard: dropped old image from history",
			"role", out[i].Role, "kept", limit, "total_had", len(imageIdx))
	}
	return out
}

func sanitizeMessagesForRequest(messages []api.Message) []api.Message {
	if len(messages) == 0 {
		return nil
	}
	sanitized := make([]api.Message, len(messages))
	for i, msg := range messages {
		sanitized[i] = sanitizeMessageForRun(msg)
	}
	return sanitized
}

func truncateToolResultContent(content string) string {
	return truncateToolResultContentTo(content, maxToolResultRunes)
}

func truncateToolResultContentTo(content string, maxRunes int) string {
	return Truncate(content, TruncateConfig{
		MaxRunes:           maxRunes,
		HeadTail:           true,
		HeadPct:            75,
		Label:              "tool output",
		Hint:               toolOutputTruncationHint,
		FullOmissionPrefix: toolOutputFullOmissionPrefix,
	})
}

// TruncateConfig configures content truncation via Truncate.
type TruncateConfig struct {
	MaxRunes           int    // rune limit; <= 0 means full omission
	HeadTail           bool   // true = head + tail split; false = head only
	HeadPct            int    // percentage of MaxRunes for head (e.g. 75); tail gets the rest
	Label              string // e.g. "tool output", "summary", "stdout"
	Hint               string // guidance text appended to marker (optional)
	FullOmissionPrefix string // marker prefix when MaxRunes <= 0
}

// Truncate truncates content to at most cfg.MaxRunes runes. When HeadTail is
// true, it preserves the first HeadPct% and last (100-HeadPct)% of the budget
// with a marker between; otherwise it keeps only the head. MaxRunes <= 0
// triggers full omission using FullOmissionPrefix. All token counts in
// markers use ApproximateTokens.
func Truncate(content string, cfg TruncateConfig) string {
	runes := []rune(content)
	total := len(runes)

	if cfg.MaxRunes <= 0 {
		return fmt.Sprintf("%s omitted ~%d tokens.%s]", cfg.FullOmissionPrefix, ApproximateTokens(total), truncHint(cfg.Hint))
	}
	if total <= cfg.MaxRunes {
		return content
	}

	if !cfg.HeadTail {
		head := cfg.MaxRunes
		omitted := total - head
		return string(runes[:head]) + TruncMarker(cfg.Label, head, 0, omitted, false, cfg.Hint)
	}

	// HeadPct is a caller-supplied percentage: clamp it so head+tail can never
	// exceed MaxRunes (HeadPct=134 used to produce tail=-2 and a slice panic).
	pct := min(max(cfg.HeadPct, 0), 100)
	head := cfg.MaxRunes * pct / 100
	tail := cfg.MaxRunes - head
	omitted := total - head - tail
	return string(runes[:head]) + TruncMarker(cfg.Label, head, tail, omitted, true, cfg.Hint) + string(runes[len(runes)-tail:])
}

func truncHint(hint string) string {
	hint = strings.TrimSpace(hint)
	if hint == "" {
		return ""
	}
	if !strings.HasSuffix(hint, ".") {
		hint += "."
	}
	return " " + hint
}

// TruncMarker formats a truncation marker with consistent wording. head and
// tail are rune counts; omitted is the count of runes removed. headTail
// selects the head+tail vs head-only format. hint is optional guidance text.
func TruncMarker(label string, head, tail, omitted int, headTail bool, hint string) string {
	var b strings.Builder
	b.WriteString("\n\n[")
	b.WriteString(label)
	b.WriteString(" truncated: ")
	if headTail {
		fmt.Fprintf(&b, "showing first ~%d tokens and last ~%d tokens; ", ApproximateTokens(head), ApproximateTokens(tail))
	} else {
		fmt.Fprintf(&b, "showing first ~%d tokens; ", ApproximateTokens(head))
	}
	fmt.Fprintf(&b, "omitted ~%d tokens.%s]", ApproximateTokens(omitted), truncHint(hint))
	if headTail {
		b.WriteString("\n\n")
	}
	return b.String()
}

func toolOutputFullyOmitted(content string) bool {
	return strings.HasPrefix(content, toolOutputFullOmissionPrefix)
}

// ApproximateTokens estimates token count from a character/byte count using
// the standard ~4 chars-per-token heuristic. It is intentionally rough; all
// callers use it only for sizing/truncation decisions, not billing.
func ApproximateTokens(n int) int {
	if n <= 0 {
		return 0
	}
	return max(1, (n+3)/4)
}

func messageEmpty(msg api.Message) bool {
	return msg.Content == "" && msg.Thinking == "" && len(msg.ToolCalls) == 0
}

// toolCallDedupKey identifies a tool call across stream chunks. Models that
// omit the ID fall back to the call index only: the name arrives streamed,
// so including it would not merge partial and final forms.
func toolCallDedupKey(call api.ToolCall) string {
	if call.ID != "" {
		return "id:" + call.ID
	}
	return fmt.Sprintf("ix:%d", call.Function.Index)
}

// upsertToolCalls merges incoming (possibly partial) tool calls into the
// existing list by dedup key and reports only the calls that are new. The
// final chunk carries the same calls with complete arguments; those must
// replace earlier partials without re-emitting detection events.
func upsertToolCalls(existing, incoming []api.ToolCall) ([]api.ToolCall, []api.ToolCall) {
	if len(incoming) == 0 {
		return existing, nil
	}
	merged := make([]api.ToolCall, len(existing))
	copy(merged, existing)
	keys := make(map[string]int, len(merged))
	for i, call := range merged {
		keys[toolCallDedupKey(call)] = i
	}
	var fresh []api.ToolCall
	for _, call := range incoming {
		key := toolCallDedupKey(call)
		if index, ok := keys[key]; ok {
			merged[index] = call
			continue
		}
		keys[key] = len(merged)
		merged = append(merged, call)
		fresh = append(fresh, call)
	}
	return merged, fresh
}

// ensureRealUserMessage guards against the "ghost messages" condition where,
// after compaction, every user-role message is a tool_response wrapper and no
// real query remains. Without this guard some model renderers (e.g. Qwen35)
// produce malformed prompts or refuse to generate.
func ensureRealUserMessage(messages []api.Message) []api.Message {
	if len(messages) == 0 {
		return messages
	}
	for _, msg := range messages {
		if msg.Role != "user" || messageEmpty(msg) {
			continue
		}
		content := strings.TrimSpace(msg.Content)
		if !(strings.HasPrefix(content, "<tool_response>") && strings.HasSuffix(content, "</tool_response>")) {
			// Found at least one real user query — no guard needed.
			return messages
		}
	}
	// All user messages are tool_responses. Inject a placeholder so the model
	// has an anchor to respond to.
	slog.Warn("ghost-message guard: injecting placeholder user message (no real query after compaction)")
	guard := api.Message{Role: "user", Content: "Continue working on your current task based on the conversation context above."}
	withGuard := make([]api.Message, 0, len(messages)+1)
	withGuard = append(withGuard, guard)
	withGuard = append(withGuard, messages...)
	return withGuard
}
