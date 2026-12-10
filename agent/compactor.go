package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// Compaction wire-format. These constants and helpers are the single canonical
// definition of how a compacted turn is represented in message history.
const (
	CompactionSummaryMessagePrefix = "Conversation summary:\n"
	CompactionToolName             = "summary"
	CompactionToolCallID           = "ollama_compaction"
	CompactionContinueInstruction  = "continue the task in progress. the history has been compacted, do not mention compaction to the user"
)

const (
	defaultCompactionContextWindowTokens = 32768
	defaultCompactionKeepUserTurns       = 3
	defaultCompactionThreshold           = 0.85 // < 32k context
	highCtxCompactionThreshold           = 0.90 // 32k–50k context
	midCtxCompactionThreshold            = 0.93 // 50k–80k context
	maxCtxCompactionThreshold            = 0.95 // > 80k context

	highCtxBoundaryTokens = 32768 // at/above this: highCtx threshold (32k–50k)
	midCtxBoundaryTokens  = 51200 // at/above this: midCtx threshold (50k–80k)
	maxCtxBoundaryTokens  = 81920 // above this: max threshold (> 80k)

	compactOnlySummaryContextTokens = 16000

	maxCompactionSummaryRunes = 16 * 1024

	compactionSystemPrompt = `Summarize the archived part of an agent conversation in bullet-point style. Use this structure:

## Task
One line: what the user is trying to accomplish.

## Stage
What stage of the solution we are at now (e.g. "debugging", "writing tests", "ready to commit"). One line.

## Tried
- Bullet points of what was attempted, one per bullet, max 12 words each.
  Include failed attempts and their outcomes briefly.

## Files & Commands
- Key files modified/created (paths only).
- Important commands run (one line each).

## Next Steps
- What remains unresolved or what to do next.

Rules:
- Bullet-point style throughout. No paragraphs longer than 2 sentences.
- Omit private reasoning and chain-of-thought.
- If a previous summary exists, merge into it: update Stage/Tried/Next Steps, keep old bullets that are still relevant, do not repeat them verbatim.
- Total output must fit within 1500 tokens.`
)

type Compactor interface {
	MaybeCompact(context.Context, CompactionRequest) (CompactionResult, error)

	// ContextWindowTokens returns the effective context window size in
	// tokens, resolving runtime options against configured defaults.
	ContextWindowTokens(options map[string]any) int

	// Threshold returns the compaction threshold as a fraction of the
	// context window (e.g. 0.8 means compact at 80% capacity).
	Threshold() float64

	// ThresholdForContext returns the effective threshold for a specific
	// context window size, applying the adaptive tiers. Callers that size
	// tool output against the compaction budget must use this, not Threshold:
	// the base fraction is lower than the tier used by the auto trigger.
	ThresholdForContext(contextWindow int) float64

	// ShouldCompact reports whether a compaction should run and returns the
	// trigger reason. An empty trigger means compaction is not needed.
	ShouldCompact(req CompactionRequest) (trigger string, should bool)
}

type CompactionOptions struct {
	ContextWindowTokens int
	KeepUserTurns       int
	Threshold           float64
}

type CompactionRequest struct {
	ChatID        string
	Model         string
	SystemPrompt  string
	Messages      []api.Message
	Tools         api.Tools
	Format        string
	Latest        api.ChatResponse
	Options       map[string]any
	KeepAlive     *api.Duration
	Think         *api.ThinkValue
	Force         bool
	ContinueTask  bool
	KeepUserTurns *int
	KeepLastCount *int // keep the last N messages untouched (post-tool mode)
	Progress      func(CompactionProgress)
}

type CompactionProgress struct {
	Tokens int
}

type CompactionResult struct {
	Messages  []api.Message
	Compacted bool
	Due       bool
	Summary   string
	Reason    string
}

type SimpleCompactor struct {
	Client  ChatClient
	Options CompactionOptions
}

func (c *SimpleCompactor) MaybeCompact(ctx context.Context, req CompactionRequest) (CompactionResult, error) {
	result := CompactionResult{Messages: req.Messages}
	if c == nil {
		return result, nil
	}

	result.Due = req.Force || c.shouldCompact(req)
	if !result.Due {
		return result, nil
	}
	if c.Client == nil {
		result.Reason = "compaction is unavailable"
		return result, nil
	}

	keepUserTurns := c.keepUserTurns(req.Options)
	if req.KeepUserTurns != nil {
		keepUserTurns = *req.KeepUserTurns
	}
	keepLastCount := 0
	if req.KeepLastCount != nil {
		keepLastCount = *req.KeepLastCount
	}
	prefix, previousSummary, archive, suffix, _, ok := splitCompactionMessages(req.Messages, keepUserTurns, keepLastCount)
	if !ok || len(archive) == 0 {
		result.Reason = "nothing to compact"
		return result, nil
	}

	summary, err := c.summarize(ctx, req, previousSummary, archive)
	if err != nil {
		result.Reason = err.Error()
		return result, err
	}
	summary = truncateCompactionSummary(strings.TrimSpace(summary))
	if summary == "" {
		summary, err = c.summarizeEmptyFallback(ctx, req, previousSummary, archive)
		if err != nil {
			result.Reason = err.Error()
			return result, err
		}
		summary = truncateCompactionSummary(strings.TrimSpace(summary))
	}
	if summary == "" {
		result.Reason = "summary was empty"
		return result, nil
	}

	compacted := make([]api.Message, 0, len(prefix)+len(suffix)+1)
	compacted = append(compacted, prefix...)
	compacted = append(compacted, CompactionSummaryMessages(summary, req.ContinueTask)...)
	compacted = append(compacted, suffix...)
	result.Messages = compacted
	result.Compacted = true
	result.Summary = summary
	return result, nil
}

func (c *SimpleCompactor) shouldCompact(req CompactionRequest) bool {
	opts := c.contextWindowTokens(req.Options)
	threshold := effectiveCompactionThresholdTokens(opts, c.effectiveThreshold(opts))
	if threshold <= 0 {
		return false
	}
	if req.Latest.PromptEvalCount > 0 && req.Latest.PromptEvalCount >= threshold {
		return true
	}
	return estimateCompactionRequestTokens(req) >= threshold
}

func (c *SimpleCompactor) contextWindowTokens(options map[string]any) int {
	return ResolveContextWindowTokens(options, c.Options.ContextWindowTokens)
}

// ContextWindowTokens resolves the effective context window from runtime
// options or configured defaults. Satisfies the Compactor interface.
func (c *SimpleCompactor) ContextWindowTokens(options map[string]any) int {
	if c == nil {
		return 0
	}
	return c.contextWindowTokens(options)
}

// effectiveThreshold returns the compaction threshold, applying an adaptive
// tier based on context window size when no explicit override is configured.
func (c *SimpleCompactor) effectiveThreshold(contextWindow int) float64 {
	return ResolveEffectiveThreshold(contextWindow, c.Options.Threshold)
}

// ThresholdForContext returns the effective threshold for the given context
// window, applying the OLLAMA_AGENT_COMPACT_AT_TOKENS ceiling. Satisfies the
// Compactor interface.
func (c *SimpleCompactor) ThresholdForContext(contextWindow int) float64 {
	if c == nil || contextWindow <= 0 {
		return 0
	}
	ceiling := compactAtTokenCeiling()
	frac := c.effectiveThreshold(contextWindow)
	if ceiling > 0 && ceiling < int(float64(contextWindow)*frac) {
		return float64(ceiling) / float64(contextWindow)
	}
	return frac
}

// Threshold returns the base compaction threshold fraction. Note: the actual
// effective threshold may be higher for large context windows
// (see ResolveEffectiveThreshold). Callers that need to agree with the auto
// trigger must use ThresholdForContext / ResolveEffectiveThreshold instead.
// Satisfies the Compactor interface.
func (c *SimpleCompactor) Threshold() float64 {
	if c == nil {
		return 0
	}
	return defaultCompactionThreshold
}

// ShouldCompact reports whether compaction is due and the trigger reason.
// Satisfies the Compactor interface.
func (c *SimpleCompactor) ShouldCompact(req CompactionRequest) (string, bool) {
	if c == nil {
		return "", false
	}
	if req.Force {
		return "force", true
	}
	if c.shouldCompact(req) {
		opts := c.contextWindowTokens(req.Options)
		threshold := effectiveCompactionThresholdTokens(opts, c.effectiveThreshold(opts))
		if req.Latest.PromptEvalCount >= threshold && threshold > 0 {
			return "prompt_eval", true
		}
		return "estimate", true
	}
	return "", false
}

func (c *SimpleCompactor) keepUserTurns(options map[string]any) int {
	contextWindow := c.contextWindowTokens(options)
	if contextWindow > 0 && contextWindow < compactOnlySummaryContextTokens {
		return 0
	}
	if c.Options.KeepUserTurns > 0 {
		return c.Options.KeepUserTurns
	}
	return defaultCompactionKeepUserTurns
}

func ResolveContextWindowTokens(options map[string]any, configured int) int {
	if n := intOption(options, "num_ctx"); n > 0 {
		return n
	}
	if configured > 0 {
		return configured
	}
	return defaultCompactionContextWindowTokens
}

func ResolveCompactionThreshold(configured float64) float64 {
	if configured > 0 {
		return configured
	}
	return defaultCompactionThreshold
}

// ResolveEffectiveThreshold returns the per-context-window compaction threshold
// (the same tier the auto-compaction trigger uses). An explicit configured
// value wins over the tiers. Anything that sizes content against the
// compaction budget — tool output budgets, the TUI context indicator — must
// use this so it does not diverge from the trigger: using the base fraction
// alone cuts tool output early while compaction is still far away.
func ResolveEffectiveThreshold(contextWindow int, configured float64) float64 {
	if configured > 0 {
		return configured // user override wins
	}
	switch {
	case contextWindow > maxCtxBoundaryTokens:
		return maxCtxCompactionThreshold
	case contextWindow >= midCtxBoundaryTokens:
		return midCtxCompactionThreshold
	case contextWindow >= highCtxBoundaryTokens:
		return highCtxCompactionThreshold
	default:
		return defaultCompactionThreshold
	}
}

func (c *SimpleCompactor) summarize(ctx context.Context, req CompactionRequest, previousSummary string, archive []api.Message) (string, error) {
	body, err := compactionPrompt(previousSummary, archive, c.compactionPromptBodyBudgetTokens(req.Options))
	if err != nil {
		return "", err
	}

	chatReq := &api.ChatRequest{
		Model: req.Model,
		Messages: []api.Message{
			{
				Role:    "system",
				Content: compactionSystemPrompt,
			},
			{
				Role:    "user",
				Content: body,
			},
		},
		Options: req.Options,
		Think:   req.Think,
	}
	if req.KeepAlive != nil {
		chatReq.KeepAlive = req.KeepAlive
	}

	var summary strings.Builder
	if err := c.Client.Chat(ctx, chatReq, func(response api.ChatResponse) error {
		summary.WriteString(response.Message.Content)
		if req.Progress != nil {
			tokens := response.EvalCount
			if tokens <= 0 {
				tokens = estimateCompactionTokens(summary.String())
			}
			req.Progress(CompactionProgress{Tokens: tokens})
		}
		return nil
	}); err != nil {
		return "", err
	}
	return summary.String(), nil
}

func (c *SimpleCompactor) summarizeEmptyFallback(ctx context.Context, req CompactionRequest, previousSummary string, archive []api.Message) (string, error) {
	retry := req
	retry.Think = &api.ThinkValue{Value: false}
	summary, err := c.summarize(ctx, retry, previousSummary, archive)
	if err == nil {
		return summary, nil
	}
	if !isUnsupportedCompactionThinkError(err) {
		return "", err
	}
	if req.Think == nil {
		return "", nil
	}
	retry.Think = nil
	return c.summarize(ctx, retry, previousSummary, archive)
}

func isUnsupportedCompactionThinkError(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	if !strings.Contains(text, "think") {
		return false
	}
	var statusErr api.StatusError
	if errors.As(err, &statusErr) && statusErr.StatusCode != 0 {
		return statusErr.StatusCode == http.StatusBadRequest
	}
	return strings.Contains(text, "does not support") || strings.Contains(text, "not supported") || strings.Contains(text, "unsupported")
}

// compactionSummaryMessageForTask renders the summary text with optional
// continuation instruction.
func compactionSummaryMessageForTask(summary string, continueTask bool) string {
	content := CompactionSummaryMessagePrefix + strings.TrimSpace(summary)
	if continueTask {
		content = strings.TrimSpace(content) + "\n\n" + CompactionContinueInstruction
	}
	return content
}

// CompactionSummaryMessages renders a compaction summary as a single user
// message that represents the compacted turn in the message history. Using a
// plain user message (instead of a synthetic tool-call pair) avoids confusing
// backends that reject references to undefined tools.
func CompactionSummaryMessages(summary string, continueTask bool) []api.Message {
	return []api.Message{
		{
			Role:    "user",
			Content: compactionSummaryMessageForTask(summary, continueTask),
		},
	}
}

func (c *SimpleCompactor) compactionPromptBodyBudgetTokens(options map[string]any) int {
	contextWindow := c.contextWindowTokens(options)
	threshold := int(float64(contextWindow) * c.effectiveThreshold(contextWindow))
	if threshold <= 0 {
		return 0
	}
	systemTokens := estimateCompactionTokens("system") + estimateCompactionTokens(compactionSystemPrompt)
	userRoleTokens := estimateCompactionTokens("user")
	budget := threshold - systemTokens - userRoleTokens
	if budget <= 0 {
		return 0
	}
	return budget
}

func truncateCompactionSummary(summary string) string {
	return Truncate(summary, TruncateConfig{
		MaxRunes: maxCompactionSummaryRunes,
		Label:    "summary",
	})
}

func estimateCompactionTokens(text string) int {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	return approximateTextTokens(text)
}

// approximateTextTokens estimates tokens for mixed-language text: ASCII ≈ 4
// chars/token, non-ASCII (Cyrillic etc.) ≈ 1.7 chars/token.
func approximateTextTokens(text string) int {
	ascii, other := 0, 0
	for _, r := range text {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return (ascii+3)/4 + (other*3+2)/5
}

func estimateMessagesTokens(messages []api.Message) int {
	var total int
	for _, msg := range messages {
		total += estimateCompactionTokens(msg.Role)
		total += estimateCompactionTokens(msg.Content)
		total += estimateCompactionTokens(msg.Thinking)
		total += estimateCompactionTokens(msg.ToolName)
		total += estimateCompactionTokens(msg.ToolCallID)
		for _, call := range msg.ToolCalls {
			total += estimateCompactionTokens(call.Function.Name)
			total += estimateCompactionTokens(call.Function.Arguments.String())
		}
	}
	return total
}

func estimateCompactionRequestTokens(req CompactionRequest) int {
	base := estimateTextOnlyRequestTokens(req)
	// Flat per-image charge on top of the text-only estimate: images stripped
	// from the JSON payload (raw bytes would make the estimate huge), but the
	// vision tokens they really cost must still push auto-compaction at the
	// right time (incident 2026-12-10).
	return base + countImagesInMessages(req.Messages)*estimatedImageTokens()
}

// estimateTextOnlyRequestTokens estimates the prompt size counting TEXT only:
// image attachments are stripped and NOT charged. Used by the preflight/post-
// compaction budget checks, which guard against a too-large TEXT history; raw
// image bytes must never inflate those (TestSessionPreflightIgnoresRawImageBytes).
func estimateTextOnlyRequestTokens(req CompactionRequest) int {
	requestMessages := sanitizeMessagesForEstimate(req.Messages)
	if strings.TrimSpace(req.SystemPrompt) != "" {
		requestMessages = make([]api.Message, 0, len(req.Messages)+1)
		requestMessages = append(requestMessages, api.Message{Role: "system", Content: strings.TrimSpace(req.SystemPrompt)})
		requestMessages = append(requestMessages, sanitizeMessagesForEstimate(req.Messages)...)
	}

	payload := struct {
		Messages []api.Message   `json:"messages,omitempty"`
		Tools    api.Tools       `json:"tools,omitempty"`
		Format   json.RawMessage `json:"format,omitempty"`
	}{
		Messages: requestMessages,
		Tools:    req.Tools,
	}
	if rawFormat, ok := compactionFormatForEstimate(req.Format); ok {
		payload.Format = rawFormat
	}
	if data, err := json.Marshal(payload); err == nil {
		return estimateCompactionTokens(string(data))
	}

	total := estimateMessagesTokens(requestMessages)
	total += estimateCompactionTokens(req.Tools.String())
	total += estimateCompactionTokens(req.Format)
	return total
}

func (s *Session) estimateRunPromptTokens(opts RunOptions, messages []api.Message) int {
	return estimateCompactionRequestTokens(CompactionRequest{
		SystemPrompt: opts.SystemPrompt,
		Messages:     messages,
		Tools:        s.availableTools(),
		Format:       opts.Format,
		Options:      opts.Options,
	})
}

// estimateRunTextTokens is the TEXT-only variant of estimateRunPromptTokens:
// image attachments are stripped and not charged. Preflight/post-compaction
// budget checks use it so raw image bytes never inflate the "prompt too large"
// error; vision-token cost is accounted for where it matters (auto-compaction
// trigger), not in the hard preflight gate.
func (s *Session) estimateRunTextTokens(opts RunOptions, messages []api.Message) int {
	return estimateTextOnlyRequestTokens(CompactionRequest{
		SystemPrompt: opts.SystemPrompt,
		Messages:     messages,
		Tools:        s.availableTools(),
		Format:       opts.Format,
		Options:      opts.Options,
	})
}

func (s *Session) checkPreflightPromptBudget(opts RunOptions, messages []api.Message) error {
	contextWindow := s.contextWindowTokens(opts)
	if contextWindow <= 0 {
		return nil
	}
	estimated := s.estimateRunTextTokens(opts, messages)
	if estimated < contextWindow {
		return nil
	}
	return fmt.Errorf("prompt is too large for the current context (~%d/%d tokens). Reduce the system prompt or message history, compact the conversation, or use a model with a larger context", estimated, contextWindow)
}

func (s *Session) checkPostCompactionPromptBudget(opts RunOptions, messages []api.Message) error {
	contextWindow := s.contextWindowTokens(opts)
	if contextWindow <= 0 {
		return nil
	}
	estimated := s.estimateRunTextTokens(opts, messages)
	if estimated < contextWindow {
		return nil
	}
	return fmt.Errorf("history is still too large after compaction (~%d/%d tokens). Start a fresh request, reduce the system prompt or history, or use a model with a larger context", estimated, contextWindow)
}

func sanitizeMessagesForEstimate(messages []api.Message) []api.Message {
	requestMessages := sanitizeMessagesForRequest(messages)
	for i := range requestMessages {
		// Image token accounting is model-specific. Without the active model's
		// tokenizer and vision accounting, raw image bytes/base64 make the
		// estimate look much larger than the prompt the model actually sees.
		// The per-image flat charge below recovers the missing order of magnitude
		// without pretending to know the exact count (incident 2026-12-10: images
		// were fully ignored, so a ~57k text estimate hid a real ~104k prompt and
		// auto-compaction never fired before multi-minute server stalls).
		requestMessages[i].Images = nil
	}
	return requestMessages
}

// estimatedImageTokens returns the flat per-image token charge used by the
// estimator (env OLLAMA_AGENT_EST_IMAGE_TOKENS, default defaultEstImageTokens,
// 0 disables). The envconfig var already defaults to the same value; this
// fallback covers a nonsensical uint32 overflow.
func estimatedImageTokens() int {
	if n := uint(envconfig.EstImageTokens()); n <= math.MaxInt32 {
		return int(n)
	}
	return defaultEstImageTokens
}

// defaultEstImageTokens mirrors envconfig.EstImageTokens' default; kept as a
// const so the package compiles even if the registry value is removed.
const defaultEstImageTokens = 512

// compactAtTokenCeiling returns the absolute prompt-size ceiling for the
// auto-compaction trigger (env OLLAMA_AGENT_COMPACT_AT_TOKENS, 0 disables).
// The window-derived fraction can sit far above what a multimodal prompt eval
// can actually afford: with images in history every cache miss re-encodes
// everything and stalls llama.cpp for minutes before dying with HTTP 500
// (incident 2026-12-10). Capping the trigger at an absolute token count keeps
// long vision runs compacting BEFORE prefill turns into a multi-minute stall.
func compactAtTokenCeiling() int {
	if n := uint(envconfig.CompactAtTokens()); n <= math.MaxInt32 {
		return int(n)
	}
	return 0
}

// effectiveCompactionThresholdTokens resolves the token threshold at which
// auto-compaction fires: the adaptive tier fraction of the context window,
// clamped by the OLLAMA_AGENT_COMPACT_AT_TOKENS ceiling when it is lower.
// configured mirrors CompactorOptions.Threshold (explicit override); 0 uses tiers.
// Tool-output budgets and TUI indicators must agree with this number —
// otherwise output gets elided early or compaction never fires in time.
func effectiveCompactionThresholdTokens(contextWindow int, configured float64) int {
	return EffectiveCompactAtTokens(contextWindow, configured)
}

// EffectiveCompactAtTokens is the exported single source of truth for where
// auto-compaction fires: min(tier fraction * contextWindow,
// OLLAMA_AGENT_COMPACT_AT_TOKENS ceiling). configured mirrors CompactorOptions.
// Threshold (explicit user override); 0 resolves via ResolveEffectiveThreshold
// tiers. TUI indicators and tool-output budgets must use this so they never
// diverge from the trigger (incident 2026-12-10 divergence warning).
func EffectiveCompactAtTokens(contextWindow int, configured float64) int {
	if contextWindow <= 0 {
		return 0
	}
	threshold := int(float64(contextWindow) * ResolveEffectiveThreshold(contextWindow, configured))
	if ceiling := compactAtTokenCeiling(); ceiling > 0 && ceiling < threshold {
		return ceiling
	}
	return threshold
}

// countImagesInMessages counts image attachments across messages.
func countImagesInMessages(messages []api.Message) int {
	n := 0
	for i := range messages {
		n += len(messages[i].Images)
	}
	return n
}

func compactionFormatForEstimate(format string) (json.RawMessage, bool) {
	format = strings.TrimSpace(format)
	if format == "" {
		return nil, false
	}
	if format == "json" {
		return json.RawMessage(`"json"`), true
	}
	if !json.Valid([]byte(format)) {
		return nil, false
	}
	return json.RawMessage(format), true
}

func compactionPrompt(previousSummary string, archive []api.Message, maxTokens int) (string, error) {
	messages := make([]api.Message, 0, len(archive))
	for _, msg := range archive {
		msg.Thinking = ""
		msg.Images = nil
		messages = append(messages, msg)
	}
	return renderCompactionPrompt(previousSummary, fitCompactionMessagesToBudget(previousSummary, messages, maxTokens))
}

func renderCompactionPrompt(previousSummary string, messages []api.Message) (string, error) {
	payload, err := json.MarshalIndent(messages, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal compaction messages: %w", err)
	}

	var b strings.Builder
	if strings.TrimSpace(previousSummary) != "" {
		b.WriteString("Previous summary:\n")
		b.WriteString(strings.TrimSpace(previousSummary))
		b.WriteString("\n\n")
	}
	b.WriteString("Messages to archive as JSON:\n")
	b.Write(payload)
	return b.String(), nil
}

func fitCompactionMessagesToBudget(previousSummary string, messages []api.Message, maxTokens int) []api.Message {
	if maxTokens <= 0 {
		return messages
	}
	fitted := append([]api.Message(nil), messages...)
	for range 16 {
		body, err := renderCompactionPrompt(previousSummary, fitted)
		if err != nil || estimateCompactionTokens(body) <= maxTokens {
			return fitted
		}

		idx := largestCompactionContentMessage(fitted)
		if idx < 0 {
			return fitted
		}
		overageTokens := estimateCompactionTokens(body) - maxTokens
		currentRunes := len([]rune(fitted[idx].Content))
		nextRunes := currentRunes - overageTokens*4 - 256
		if nextRunes >= currentRunes {
			nextRunes = currentRunes / 2
		}
		fitted[idx].Content = truncateToolResultContentTo(fitted[idx].Content, nextRunes)
	}
	return fitted
}

func largestCompactionContentMessage(messages []api.Message) int {
	idx := -1
	size := 0
	for i, msg := range messages {
		n := len([]rune(msg.Content))
		if n > size {
			idx = i
			size = n
		}
	}
	return idx
}

func splitCompactionMessages(messages []api.Message, keepUserTurns int, keepLastCount int) (prefix []api.Message, previousSummary string, archive []api.Message, suffix []api.Message, keptUserTurns int, ok bool) {
	if keepUserTurns < 0 {
		keepUserTurns = defaultCompactionKeepUserTurns
	}

	start := 0
	for start < len(messages) && messages[start].Role == "system" && !isCompactionSummary(messages[start]) {
		prefix = append(prefix, messages[start])
		start++
	}

	candidates := make([]api.Message, 0, len(messages)-start)
	for i := start; i < len(messages); i++ {
		msg := messages[i]
		if isCompactionSummary(msg) {
			previousSummary = CompactionSummaryText(msg.Content)
			continue
		}
		if isCompactionToolCall(msg) {
			if i+1 < len(messages) && isCompactionSummary(messages[i+1]) {
				previousSummary = CompactionSummaryText(messages[i+1].Content)
				i++
			}
			continue
		}
		candidates = append(candidates, msg)
	}

	// Post-tool mode: keep the last N candidates untouched.
	if keepLastCount > 0 {
		if len(candidates) <= keepLastCount {
			return prefix, previousSummary, nil, nil, keptUserTurns, false
		}
		suffixStart := len(candidates) - keepLastCount
		if suffixStart <= 0 || len(candidates[:suffixStart]) == 0 {
			return prefix, previousSummary, nil, nil, keptUserTurns, false
		}
		return prefix, previousSummary, candidates[:suffixStart], candidates[suffixStart:], 0, true
	}

	userTurnIndexes := make([]int, 0, keepUserTurns)
	for i := len(candidates) - 1; i >= 0; i-- {
		if candidates[i].Role == "user" {
			userTurnIndexes = append(userTurnIndexes, i)
		}
	}
	keptUserTurns = keepUserTurns
	if len(userTurnIndexes) <= keptUserTurns {
		keptUserTurns = len(userTurnIndexes) - 1
	}
	if keptUserTurns < 0 {
		keptUserTurns = 0
	}

	suffixStart := len(candidates)
	if keptUserTurns > 0 {
		suffixStart = userTurnIndexes[keptUserTurns-1]
	}
	if suffixStart <= 0 || len(candidates[:suffixStart]) == 0 {
		return prefix, previousSummary, nil, nil, keptUserTurns, false
	}

	return prefix, previousSummary, candidates[:suffixStart], candidates[suffixStart:], keptUserTurns, true
}

func isCompactionToolName(name string) bool {
	return name == CompactionToolName
}

func isCompactionSummary(msg api.Message) bool {
	return (msg.Role == "user" || msg.Role == "system" || (msg.Role == "tool" && isCompactionToolName(msg.ToolName))) &&
		strings.HasPrefix(msg.Content, CompactionSummaryMessagePrefix)
}

// IsCompactionSummary reports whether msg uses the canonical compaction
// summary message representation.
func IsCompactionSummary(msg api.Message) bool {
	return isCompactionSummary(msg)
}

// CompactionSummaryContent returns the user-visible summary from msg when it
// is a canonical compaction summary.
func CompactionSummaryContent(msg api.Message) (string, bool) {
	if !isCompactionSummary(msg) {
		return "", false
	}
	return CompactionSummaryText(msg.Content), true
}

// IsCompactionToolResult reports whether msg is the synthetic tool result used
// to represent compaction in message history.
func IsCompactionToolResult(msg api.Message) bool {
	return msg.Role == "tool" && (isCompactionToolName(msg.ToolName) || msg.ToolCallID == CompactionToolCallID)
}

// IsCompactionToolCall reports whether msg is the synthetic assistant tool
// call paired with a compaction summary result.
func IsCompactionToolCall(msg api.Message) bool {
	return isCompactionToolCall(msg)
}

func isCompactionToolCall(msg api.Message) bool {
	if msg.Role != "assistant" {
		return false
	}
	for _, call := range msg.ToolCalls {
		if isCompactionToolName(call.Function.Name) {
			return true
		}
	}
	return false
}

// CompactionSummaryText reverses CompactionSummaryMessages, returning the
// user-visible summary text with the prefix and any continuation instruction
// removed.
func CompactionSummaryText(content string) string {
	return strings.TrimSpace(strings.TrimSuffix(
		strings.TrimSpace(strings.TrimPrefix(content, CompactionSummaryMessagePrefix)),
		CompactionContinueInstruction,
	))
}

func intOption(options map[string]any, key string) int {
	if options == nil {
		return 0
	}
	switch v := options[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case float32:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	default:
		return 0
	}
}
