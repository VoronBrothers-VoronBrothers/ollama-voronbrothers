package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// TestMain isolates the agent package from the real env files: HOME points at
// an empty temp dir AND system env-file dirs are replaced with an EMPTY one, so
// neither ~/.ollama/env nor /etc/ollama/env leak into assertions that use
// t.Setenv (machine-level lines like OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM used to
// silently override test values and break compaction/view_image math).
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "agent-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", tmp)
	envconfig.SetEnvFileDirsForTest(filepath.Join(tmp, "etc-empty")) // no system file
	resetEnvConfigCacheForTest()
	code := m.Run()
	resetEnvConfigCacheForTest()
	os.RemoveAll(tmp)
	os.Exit(code)
}

// resetEnvConfigCacheForTest re-reads the env files so the isolated HOME
// above takes effect (envconfig caches with sync.Once otherwise).
func resetEnvConfigCacheForTest() {
	envconfig.ResetCacheForTest()
}

type fakeClient struct {
	calls     int
	responses [][]api.ChatResponse
	requests  []*api.ChatRequest
	delay     time.Duration
	err       error
}

func (c *fakeClient) Chat(ctx context.Context, req *api.ChatRequest, fn api.ChatResponseFunc, _ ...func()) error {
	time.Sleep(c.delay)

	c.requests = append(c.requests, req)
	if c.calls >= len(c.responses) {
		return nil
	}
	responses := c.responses[c.calls]
	c.calls++
	for _, response := range responses {
		if err := fn(response); err != nil {
			return err
		}
	}
	return c.err
}

type staticTool struct{}

type approvalTestTool struct {
	called *bool
}

type namedApprovalTestTool struct {
	name string
}

type cwdTestTool struct{}

type largeTool struct{}

type preTruncatedTool struct{}

type cancelingTool struct {
	cancel context.CancelFunc
}

type cancelAfterToolCallClient struct {
	cancel context.CancelFunc
}

type recordingCompactor struct {
	requests []CompactionRequest
}

type oversizedCompactor struct {
	requests []CompactionRequest
}

type recordingEventSink struct {
	events []Event
}

func (s *recordingEventSink) Emit(event Event) error {
	s.events = append(s.events, event)
	return nil
}

func hasEventType(events []Event, eventType EventType) bool {
	for _, event := range events {
		if event.Type == eventType {
			return true
		}
	}
	return false
}

func hasEventWithTokens(events []Event, eventType EventType, tokens int) bool {
	for _, event := range events {
		if event.Type == eventType && event.Tokens == tokens {
			return true
		}
	}
	return false
}

func TestSessionEmitsToAllSinksAfterError(t *testing.T) {
	errSink := EventSinkFunc(func(Event) error {
		return errors.New("sink failed")
	})
	events := &recordingEventSink{}
	session := &Session{EventSinks: []EventSink{errSink, events}}

	err := session.emit(Event{Type: EventRunFinished})
	if err == nil {
		t.Fatal("emit should return the first sink error")
	}
	if !hasEventType(events.events, EventRunFinished) {
		t.Fatalf("later sink did not receive event after earlier error: %#v", events.events)
	}
}

func (c cancelAfterToolCallClient) Chat(ctx context.Context, req *api.ChatRequest, fn api.ChatResponseFunc, _ ...func()) error {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "skip me")
	if err := fn(api.ChatResponse{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
		ID: "call-1",
		Function: api.ToolCallFunction{
			Name:      "echo_tool",
			Arguments: args,
		},
	}}}}); err != nil {
		return err
	}
	c.cancel()
	return context.Canceled
}

func (c *recordingCompactor) MaybeCompact(_ context.Context, req CompactionRequest) (CompactionResult, error) {
	c.requests = append(c.requests, req)
	result := CompactionResult{Messages: req.Messages, Due: true}
	if len(req.Messages) > 0 && req.Messages[len(req.Messages)-1].Role == "tool" {
		result.Messages = CompactionSummaryMessages("tool result summarized", false)
		result.Compacted = true
		result.Summary = "tool result summarized"
	}
	return result, nil
}

func (c *recordingCompactor) ContextWindowTokens(options map[string]any) int {
	return ResolveContextWindowTokens(options, 0)
}
func (c *recordingCompactor) Threshold() float64              { return 0 }
func (c *recordingCompactor) ThresholdForContext(int) float64 { return 0 }
func (c *recordingCompactor) ShouldCompact(_ CompactionRequest) (string, bool) {
	return "", false
}

func (c *oversizedCompactor) MaybeCompact(_ context.Context, req CompactionRequest) (CompactionResult, error) {
	c.requests = append(c.requests, req)
	summary := strings.Repeat("oversized summary ", 300)
	return CompactionResult{
		Messages:  CompactionSummaryMessages(summary, req.ContinueTask),
		Compacted: true,
		Due:       true,
		Summary:   summary,
	}, nil
}

func (c *oversizedCompactor) ContextWindowTokens(options map[string]any) int {
	return ResolveContextWindowTokens(options, 0)
}
func (c *oversizedCompactor) Threshold() float64              { return 0 }
func (c *oversizedCompactor) ThresholdForContext(int) float64 { return 0 }
func (c *oversizedCompactor) ShouldCompact(_ CompactionRequest) (string, bool) {
	return "", false
}

type recordingApprovalPrompter struct {
	requests []ApprovalRequest
	results  []Approval
}

func approvalStateForTest(allowAll bool, scopes map[string]bool) *ApprovalState {
	state := &ApprovalState{}
	state.Set(allowAll, scopes)
	return state
}

func (staticTool) Name() string {
	return "echo_tool"
}

func (staticTool) Description() string {
	return "echoes a value"
}

func (staticTool) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("value", api.ToolProperty{Type: api.PropertyType{"string"}})
	return api.ToolFunction{
		Name:        "echo_tool",
		Description: "echoes a value",
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
		},
	}
}

func (staticTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	return ToolResult{Content: "tool says hello"}, nil
}

func (largeTool) Name() string {
	return "large_tool"
}

func (largeTool) Description() string {
	return "returns a large result"
}

func (largeTool) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        "large_tool",
		Description: "returns a large result",
		Parameters: api.ToolFunctionParameters{
			Type: "object",
		},
	}
}

func (largeTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	return ToolResult{Content: strings.Repeat("x", maxToolResultRunes+100)}, nil
}

func (preTruncatedTool) Name() string {
	return "pre_truncated_tool"
}

func (preTruncatedTool) Description() string {
	return "returns a large result that is already marked as truncated"
}

func (preTruncatedTool) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        "pre_truncated_tool",
		Description: "returns a large result that is already marked as truncated",
		Parameters: api.ToolFunctionParameters{
			Type: "object",
		},
	}
}

func (preTruncatedTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	content := strings.Repeat("x", smallContextToolResultRunes) +
		"\n\n[tool output truncated: showing first ~1500 tokens; omitted ~999 tokens. Use a narrower command, line range, or search query if more detail is needed.]\n\n" +
		strings.Repeat("y", smallContextToolResultRunes)
	return ToolResult{Content: content}, nil
}

func (t cancelingTool) Name() string {
	return "cancel_tool"
}

func (t cancelingTool) Description() string {
	return "cancels while running"
}

func (t cancelingTool) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: api.ToolFunctionParameters{
			Type: "object",
		},
	}
}

func (t cancelingTool) Execute(ctx context.Context, _ ToolContext, _ map[string]any) (ToolResult, error) {
	t.cancel()
	<-ctx.Done()
	return ToolResult{}, ctx.Err()
}

func (t approvalTestTool) Name() string {
	return "approval_tool"
}

func (t approvalTestTool) Description() string {
	return "requires approval"
}

func (t approvalTestTool) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        "approval_tool",
		Description: "requires approval",
		Parameters: api.ToolFunctionParameters{
			Type: "object",
		},
	}
}

func (t approvalTestTool) RequiresApproval(map[string]any) bool {
	return true
}

func (t approvalTestTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	if t.called != nil {
		*t.called = true
	}
	return ToolResult{Content: "approved"}, nil
}

func (t namedApprovalTestTool) Name() string {
	return t.name
}

func (t namedApprovalTestTool) Description() string {
	return "requires approval"
}

func (t namedApprovalTestTool) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        t.name,
		Description: "requires approval",
		Parameters: api.ToolFunctionParameters{
			Type: "object",
		},
	}
}

func (t namedApprovalTestTool) RequiresApproval(map[string]any) bool {
	return true
}

func (t namedApprovalTestTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	return ToolResult{Content: "approved"}, nil
}

// ApprovalScope mimics the Bash tool's command-scoping behavior so tests can
// exercise the shell approval flow without importing the tools package.
func (t namedApprovalTestTool) ApprovalScope(args map[string]any) string {
	if t.name == "bash" || t.name == "powershell" {
		if cmd, ok := args["command"].(string); ok {
			cmd = strings.TrimSpace(cmd)
			if cmd != "" {
				return t.name + "\x00" + cmd
			}
		}
	}
	return t.name
}

func (p *recordingApprovalPrompter) PromptApproval(_ context.Context, req ApprovalRequest) (Approval, error) {
	p.requests = append(p.requests, req)
	if len(p.results) == 0 {
		return Approval{Allow: true}, nil
	}
	result := p.results[0]
	p.results = p.results[1:]
	return result, nil
}

func (cwdTestTool) Name() string {
	return "cwd_tool"
}

func (cwdTestTool) Description() string {
	return "tests cwd state"
}

func (cwdTestTool) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("mode", api.ToolProperty{Type: api.PropertyType{"string"}})
	props.Set("path", api.ToolProperty{Type: api.PropertyType{"string"}})
	return api.ToolFunction{
		Name:        "cwd_tool",
		Description: "tests cwd state",
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
		},
	}
}

func (cwdTestTool) RequiresApproval(map[string]any) bool {
	return true
}

func (cwdTestTool) Execute(_ context.Context, toolCtx ToolContext, args map[string]any) (ToolResult, error) {
	switch args["mode"] {
	case "set":
		path, _ := args["path"].(string)
		return ToolResult{Content: "changed", WorkingDir: filepath.Join(toolCtx.WorkingDir, path)}, nil
	case "escape":
		return ToolResult{Content: "escaped", WorkingDir: filepath.Dir(toolCtx.WorkingDir)}, nil
	default:
		return ToolResult{Content: toolCtx.WorkingDir}, nil
	}
}

func TestSessionRunsToolLoop(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")

	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: args,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}

	registry := &Registry{}
	registry.Register(staticTool{})

	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if client.calls != 2 {
		t.Fatalf("client calls = %d, want 2", client.calls)
	}
	if len(result.Messages) != 4 {
		t.Fatalf("messages = %d, want 4", len(result.Messages))
	}
	if result.Messages[2].Role != "tool" || result.Messages[2].Content != "tool says hello" {
		t.Fatalf("tool message = %#v", result.Messages[2])
	}
	if len(client.requests[0].Tools) != 1 {
		t.Fatalf("first request tools = %d, want 1", len(client.requests[0].Tools))
	}
	if len(client.requests[1].Messages) != 3 {
		t.Fatalf("second request messages = %d, want 3", len(client.requests[1].Messages))
	}
}

func TestSessionAddsSystemPromptOnlyToRequest(t *testing.T) {
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	session := &Session{Client: client}

	_, err := session.Run(context.Background(), RunOptions{
		ChatID:       "chat-1",
		Model:        "model",
		SystemPrompt: "available context: go-code",
		NewMessages:  []api.Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(client.requests))
	}
	reqMessages := client.requests[0].Messages
	if len(reqMessages) != 2 || reqMessages[0].Role != "system" || reqMessages[0].Content != "available context: go-code" {
		t.Fatalf("request messages = %#v", reqMessages)
	}
}

func TestSessionChatRequestMatchesRunRequest(t *testing.T) {
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{Client: client, Tools: registry}
	opts := RunOptions{
		ChatID:       "chat-1",
		Model:        "model",
		SystemPrompt: "available context: go-code",
		NewMessages:  []api.Message{{Role: "user", Content: "hello"}},
		Format:       "json",
		Options:      map[string]any{"temperature": 0.5},
	}

	want := buildChatRequest(opts, opts.NewMessages, registry.Tools())
	_, err := session.Run(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(client.requests))
	}
	gotJSON, err := json.Marshal(client.requests[0])
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("ChatRequest mismatch\ngot:  %s\nwant: %s", gotJSON, wantJSON)
	}
}

func TestSessionAccumulatesStreamingAssistantMessage(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	responses := make([]api.ChatResponse, 0, 100)
	var wantContent, wantThinking string
	for range 99 {
		wantContent += "x"
		wantThinking += "t"
		responses = append(responses, api.ChatResponse{
			Message: api.Message{Role: "assistant", Content: "x", Thinking: "t"},
		})
	}
	toolCall := api.ToolCall{
		ID: "call-1",
		Function: api.ToolCallFunction{
			Name:      "echo_tool",
			Arguments: args,
		},
	}
	responses = append(responses, api.ChatResponse{
		Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{toolCall}},
	})

	session := &Session{
		Client: &fakeClient{responses: [][]api.ChatResponse{responses}},
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "stream"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(result.Messages) != 2 || result.Messages[1].Content != wantContent || result.Messages[1].Thinking != wantThinking || len(result.Messages[1].ToolCalls) != 1 {
		t.Fatalf("result messages = %#v", result.Messages)
	}
}

func TestSessionRequestHistoryKeepsThinkingAndServerToolCallIDs(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", Thinking: "private chain"}},
				{Message: api.Message{Role: "assistant", Content: "I'll check."}},
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "volatile-random-id",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: args,
					},
				}}}},
			},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.requests))
	}

	secondRequestMessages := client.requests[1].Messages
	if len(secondRequestMessages) != 3 {
		t.Fatalf("second request messages = %#v", secondRequestMessages)
	}
	assistant := secondRequestMessages[1]
	if assistant.Role != "assistant" {
		t.Fatalf("second request assistant = %#v", assistant)
	}
	if assistant.Thinking != "private chain" {
		t.Fatalf("assistant thinking = %q, want preserved", assistant.Thinking)
	}
	if len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].ID != "volatile-random-id" {
		t.Fatalf("assistant tool calls = %#v", assistant.ToolCalls)
	}
	tool := secondRequestMessages[2]
	if tool.Role != "tool" || tool.ToolCallID != "volatile-random-id" {
		t.Fatalf("tool result message = %#v", tool)
	}
	if len(result.Messages) < 3 || result.Messages[1].Thinking != "private chain" {
		t.Fatalf("visible result messages lost thinking: %#v", result.Messages)
	}
}

func TestSessionKeepsPartialStreamOnCancellation(t *testing.T) {
	session := &Session{
		Client: &fakeClient{
			responses: [][]api.ChatResponse{{
				{Message: api.Message{Role: "assistant", Content: "partial "}},
				{Message: api.Message{Role: "assistant", Content: "answer"}},
			}},
			err: context.Canceled,
		},
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "cancel"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) != 2 || result.Messages[1].Content != "partial answer" {
		t.Fatalf("result messages = %#v", result.Messages)
	}
}

func TestSessionCancellationKeepsPartialResultWhenUISinkCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	trace := &recordingEventSink{}
	session := &Session{
		Client: &fakeClient{
			responses: [][]api.ChatResponse{{
				{Message: api.Message{Role: "assistant", Content: "partial"}},
			}},
			err: context.Canceled,
		},
		EventSinks: []EventSink{
			EventSinkFunc(func(event Event) error {
				if event.Type == EventRunFinished {
					return context.Canceled
				}
				return nil
			}),
			trace,
		},
	}

	result, err := session.Run(ctx, RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "cancel"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || len(result.Messages) != 2 || result.Messages[1].Content != "partial" {
		t.Fatalf("result messages = %#v, want partial assistant result", result)
	}
	if !hasEventType(trace.events, EventRunFinished) {
		t.Fatalf("trace sink did not receive run finished event: %#v", trace.events)
	}
}

func TestSessionTreatsHTTPContextCanceledStringAsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	client := &fakeClient{err: errors.New(`Post "http://127.0.0.1:11434/api/chat": context canceled`)}
	session := &Session{Client: client}

	result, err := session.Run(ctx, RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("Run returned error for canceled HTTP request: %v", err)
	}
	if result == nil {
		t.Fatal("Run returned nil result")
	}
	if len(result.Messages) != 1 || result.Messages[0].Content != "hello" {
		t.Fatalf("messages = %#v, want original user message only", result.Messages)
	}
}

func TestSessionDisabledToolsOmitToolsAndReturnsDisabledResults(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "tools are off"}}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	events := &recordingEventSink{}
	session := &Session{
		Client:       client,
		EventSinks:   []EventSink{events},
		Tools:        registry,
		DisableTools: true,
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(client.requests))
	}
	if got := len(client.requests[0].Tools); got != 0 {
		t.Fatalf("advertised tools = %d, want 0", got)
	}
	secondMessages := client.requests[1].Messages
	if len(secondMessages) != 3 {
		t.Fatalf("second request messages = %#v", secondMessages)
	}
	if secondMessages[2].Role != "tool" || secondMessages[2].ToolCallID != "call-1" || secondMessages[2].Content != toolExecutionDisabledMessage {
		t.Fatalf("disabled tool message = %#v", secondMessages[2])
	}
	if len(result.Messages) != 4 || result.Messages[2].Content != toolExecutionDisabledMessage {
		t.Fatalf("result messages = %#v", result.Messages)
	}
	var sawDetected, sawDisabled bool
	for _, event := range events.events {
		if event.Type == EventToolCallDetected {
			sawDetected = true
		}
		if event.Type == EventToolFinished && event.ToolStatus == ToolStatusDisabled && event.Content == toolExecutionDisabledMessage {
			sawDisabled = true
		}
	}
	if !sawDetected || !sawDisabled {
		t.Fatalf("events missing detected/disabled: %#v", events.events)
	}
}

func TestSessionCancellationAfterToolCallAppendsSkippedToolMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{
		Client:        cancelAfterToolCallClient{cancel: cancel},
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(ctx, RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "cancel after tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) != 3 {
		t.Fatalf("messages = %#v", result.Messages)
	}
	if len(result.Messages[1].ToolCalls) != 1 {
		t.Fatalf("assistant tool calls = %#v", result.Messages[1])
	}
	if result.Messages[2].Role != "tool" || result.Messages[2].ToolCallID != "call-1" {
		t.Fatalf("skipped tool message = %#v", result.Messages[2])
	}
	if !strings.Contains(result.Messages[2].Content, "run was canceled") {
		t.Fatalf("skipped content = %q", result.Messages[2].Content)
	}
}

func TestSessionCancellationDuringToolExecutionAppendsToolMessage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	events := &recordingEventSink{}
	registry := &Registry{}
	registry.Register(cancelingTool{cancel: cancel})
	client := &fakeClient{responses: [][]api.ChatResponse{{
		{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
			ID: "call-1",
			Function: api.ToolCallFunction{
				Name: "cancel_tool",
			},
		}}}},
	}}}
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		EventSinks:    []EventSink{events},
	}

	result, err := session.Run(ctx, RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "cancel during tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) != 3 {
		t.Fatalf("messages = %#v", result.Messages)
	}
	if result.Messages[2].Role != "tool" || result.Messages[2].ToolCallID != "call-1" {
		t.Fatalf("tool message = %#v", result.Messages[2])
	}
	if !strings.Contains(result.Messages[2].Content, "context canceled") {
		t.Fatalf("tool content = %q", result.Messages[2].Content)
	}
	var finished *Event
	for i := range events.events {
		if events.events[i].Type == EventRunFinished {
			finished = &events.events[i]
		}
	}
	if finished == nil {
		t.Fatalf("run finished event missing: %#v", events.events)
	}
	if finished.Status != RunStatusCanceled {
		t.Fatalf("run status = %q, want canceled", finished.Status)
	}
}

func TestSessionToolLoopAllowsRoundsUnderDefaultCap(t *testing.T) {
	responses := make([][]api.ChatResponse, 0, 26)
	for i := range 25 {
		args := api.NewToolCallFunctionArguments()
		args.Set("value", "hello")
		responses = append(responses, []api.ChatResponse{{
			Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
				ID: "call-" + string(rune('a'+i)),
				Function: api.ToolCallFunction{
					Name:      "echo_tool",
					Arguments: args,
				},
			}}},
		}})
	}
	responses = append(responses, []api.ChatResponse{{
		Message: api.Message{Role: "assistant", Content: "done"},
	}})

	client := &fakeClient{responses: responses}
	registry := &Registry{}
	registry.Register(staticTool{})

	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	if _, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "keep going"}},
	}); err != nil {
		t.Fatal(err)
	}

	if client.calls != 26 {
		t.Fatalf("client calls = %d, want 26", client.calls)
	}
}

func TestSessionLocalToolRoundLimitAppendsSkippedToolMessages(t *testing.T) {
	firstArgs := api.NewToolCallFunctionArguments()
	firstArgs.Set("value", "first")
	secondArgs := api.NewToolCallFunctionArguments()
	secondArgs.Set("value", "second")
	thirdArgs := api.NewToolCallFunctionArguments()
	thirdArgs.Set("value", "third")

	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: firstArgs,
					},
				}}},
			}},
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{
					{
						ID: "call-2",
						Function: api.ToolCallFunction{
							Name:      "echo_tool",
							Arguments: secondArgs,
						},
					},
					{
						ID: "call-3",
						Function: api.ToolCallFunction{
							Name:      "echo_tool",
							Arguments: thirdArgs,
						},
					},
				}},
			}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:        "chat-1",
		Model:         "test:local",
		NewMessages:   []api.Message{{Role: "user", Content: "hit cap"}},
		MaxToolRounds: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "tool round limit reached after 1 rounds") {
		t.Fatalf("error = %v, want tool-round limit", err)
	}
	if result == nil {
		t.Fatal("expected partial result with skipped tool messages")
	}
	if len(result.Messages) != 6 {
		t.Fatalf("messages = %#v", result.Messages)
	}
	for i, wantID := range []string{"call-2", "call-3"} {
		msg := result.Messages[4+i]
		if msg.Role != "tool" || msg.ToolCallID != wantID {
			t.Fatalf("skipped tool %d = %#v", i, msg)
		}
		if !strings.Contains(msg.Content, "max tool-round limit of 1") {
			t.Fatalf("skipped content = %q", msg.Content)
		}
	}
}

func TestSessionLocalToolLoopStopsAtDefaultRoundCap(t *testing.T) {
	responses := make([][]api.ChatResponse, 0, defaultMaxToolRounds+1)
	for range defaultMaxToolRounds + 1 {
		args := api.NewToolCallFunctionArguments()
		args.Set("value", "hello")
		responses = append(responses, []api.ChatResponse{{
			Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
				ID: "call",
				Function: api.ToolCallFunction{
					Name:      "echo_tool",
					Arguments: args,
				},
			}}},
		}})
	}

	client := &fakeClient{responses: responses}
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	_, err := session.Run(context.Background(), RunOptions{
		Model:       "test:local",
		NewMessages: []api.Message{{Role: "user", Content: "keep going"}},
	})
	if err == nil || !strings.Contains(err.Error(), "tool round limit reached after 1000 rounds") {
		t.Fatalf("error = %v, want default tool round limit", err)
	}
	if client.calls != defaultMaxToolRounds+1 {
		t.Fatalf("client calls = %d, want %d", client.calls, defaultMaxToolRounds+1)
	}
}

func TestSessionCloudToolLoopHonorsExplicitRoundCap(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	client := &fakeClient{responses: [][]api.ChatResponse{
		{{
			Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
				ID: "call-1",
				Function: api.ToolCallFunction{
					Name:      "echo_tool",
					Arguments: args,
				},
			}}},
		}},
		{{
			Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
				ID: "call-2",
				Function: api.ToolCallFunction{
					Name:      "echo_tool",
					Arguments: args,
				},
			}}},
		}},
	}}
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:         "test:cloud",
		NewMessages:   []api.Message{{Role: "user", Content: "keep going"}},
		MaxToolRounds: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "tool round limit reached after 1 rounds") {
		t.Fatalf("error = %v, want explicit tool-round limit", err)
	}
	if result == nil {
		t.Fatal("expected partial result with skipped tool message")
	}
	if client.calls != 2 {
		t.Fatalf("client calls = %d, want 2", client.calls)
	}
}

func TestSessionToolLoopNegativeLimitIsUnlimited(t *testing.T) {
	responses := make([][]api.ChatResponse, 0, defaultMaxToolRounds+2)
	for range defaultMaxToolRounds + 1 {
		args := api.NewToolCallFunctionArguments()
		args.Set("value", "hello")
		responses = append(responses, []api.ChatResponse{{
			Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
				ID: "call",
				Function: api.ToolCallFunction{
					Name:      "echo_tool",
					Arguments: args,
				},
			}}},
		}})
	}
	responses = append(responses, []api.ChatResponse{{
		Message: api.Message{Role: "assistant", Content: "done"},
	}})

	client := &fakeClient{responses: responses}
	registry := &Registry{}
	registry.Register(staticTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	if _, err := session.Run(context.Background(), RunOptions{
		Model:         "model",
		NewMessages:   []api.Message{{Role: "user", Content: "keep going"}},
		MaxToolRounds: -1,
	}); err != nil {
		t.Fatal(err)
	}
	if client.calls != defaultMaxToolRounds+2 {
		t.Fatalf("client calls = %d, want %d", client.calls, defaultMaxToolRounds+2)
	}
}

func TestSessionTruncatesLargeToolResultsBeforeHistory(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "large_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(largeTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) < 3 {
		t.Fatalf("messages = %#v", result.Messages)
	}
	content := result.Messages[2].Content
	// With spillover: large tool outputs (>15k runes) go to a file; context gets preview + pointer.
	if !strings.Contains(content, "Tool output spilled to file") {
		t.Fatalf("tool content missing spill marker: %q", content)
	}
	if !strings.Contains(content, "ollama-spill/") {
		t.Fatalf("tool content missing spill path: %q", content)
	}
	// Spilled replacement keeps head + tail previews — well under maxToolResultRunes.
	if xCount := strings.Count(content, "x"); xCount > spillPreviewRunes+spillTailRunes+1 {
		t.Fatalf("spilled preview x count = %d, want at most %d", xCount, spillPreviewRunes+spillTailRunes+1)
	}
	requestContent := client.requests[1].Messages[2].Content
	if !strings.Contains(requestContent, "Tool output spilled to file") {
		t.Fatalf("second model request did not use spilled tool content: %q", requestContent[:min(len(requestContent), 80)])
	}
}

func TestSessionSmallContextUsesLowerToolResultPreviewCap(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "large_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(largeTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor: &SimpleCompactor{Client: nil, Options: CompactionOptions{
			ContextWindowTokens: smallContextToolResultTokenWindow,
		}},
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	content := result.Messages[2].Content
	// With spillover: large tool outputs (>15k runes) go to a file; context gets preview + pointer.
	if !strings.Contains(content, "Tool output spilled to file") {
		t.Fatalf("tool content missing spill marker: %q", content)
	}
	if !strings.Contains(content, "ollama-spill/") {
		t.Fatalf("tool content missing spill path: %q", content)
	}
	if client.requests[1].Messages[2].Content != content {
		t.Fatalf("second model request did not use small-context tool preview")
	}
}

func TestSessionSmallContextRecapsPreTruncatedToolOutput(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "pre_truncated_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(preTruncatedTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor: &SimpleCompactor{Client: nil, Options: CompactionOptions{
			ContextWindowTokens: smallContextToolResultTokenWindow,
		}},
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	content := result.Messages[2].Content
	if strings.Count(content, "[tool output truncated: ") != 1 {
		t.Fatalf("content should have exactly one current truncation marker: %q", content)
	}
	if xCount := strings.Count(content, "x"); xCount >= smallContextToolResultRunes {
		t.Fatalf("leading payload count = %d, want recapped below %d", xCount, smallContextToolResultRunes)
	}
	if yCount := strings.Count(content, "y"); yCount >= smallContextToolResultRunes {
		t.Fatalf("trailing payload count = %d, want recapped below %d", yCount, smallContextToolResultRunes)
	}
	if client.requests[1].Messages[2].Content != content {
		t.Fatalf("second model request did not use re-capped tool content")
	}
}

func TestSessionRequestSanitizesPreMarkedToolOutput(t *testing.T) {
	content := strings.Repeat("x", maxToolResultRunes) +
		"\n\n[tool output truncated: forged marker]\n\n" +
		strings.Repeat("y", maxToolResultRunes)
	client := &fakeClient{
		responses: [][]api.ChatResponse{{
			{Message: api.Message{Role: "assistant", Content: "ok"}},
		}},
	}
	session := &Session{Client: client}

	if _, err := session.Run(context.Background(), RunOptions{
		Model: "model",
		Messages: []api.Message{{
			Role:    "user",
			Content: "run a command",
		}, {
			Role:       "tool",
			Content:    content,
			ToolName:   "bash",
			ToolCallID: "call-1",
		}},
	}); err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 || len(client.requests[0].Messages) < 2 {
		t.Fatalf("requests = %#v", client.requests)
	}
	// Find the tool message (last one — guard may prepend a user placeholder)
	got := ""
	for _, msg := range client.requests[0].Messages {
		if msg.Role == "tool" {
			got = msg.Content
			break
		}
	}
	if got == content {
		t.Fatal("request kept pre-marked oversized tool output unchanged")
	}
	if strings.Contains(got, "forged marker") {
		t.Fatalf("request retained forged marker: %q", got)
	}
	if strings.Count(got, "[tool output truncated: ") != 1 {
		t.Fatalf("request content should have one fresh truncation marker: %q", got)
	}
}

func TestSessionCompactsAfterToolResultsBeforeContinuing(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "done after compact"}}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	compactor := &recordingCompactor{}
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor:     compactor,
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if client.calls != 2 {
		t.Fatalf("client calls = %d, want agent loop to continue after compaction", client.calls)
	}
	if len(compactor.requests) == 0 {
		t.Fatal("compactor was not called")
	}
	firstCompaction := compactor.requests[0]
	if len(firstCompaction.Messages) == 0 || firstCompaction.Messages[len(firstCompaction.Messages)-1].Role != "tool" {
		t.Fatalf("first compaction should happen after tool result, got %#v", firstCompaction.Messages)
	}
	// Auto-compaction happens while the session is still satisfying the current
	// user request, so the synthetic compaction tool result should tell the
	// model to continue without surfacing compaction.
	if !firstCompaction.ContinueTask {
		t.Fatal("automatic compaction should request a continue-task tool result")
	}
	secondRequestMessages := client.requests[1].Messages
	if len(secondRequestMessages) == 0 || !strings.Contains(secondRequestMessages[len(secondRequestMessages)-1].Content, "tool result summarized") {
		t.Fatalf("second model request did not use compacted messages: %#v", secondRequestMessages)
	}
	if got := result.Messages[len(result.Messages)-1].Content; got != "done after compact" {
		t.Fatalf("final response = %q", got)
	}
}

func TestSessionDisableAutoCompactionSkipsCompactor(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "done without compact"}}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	compactor := &recordingCompactor{}
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor:     compactor,
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:                 "model",
		NewMessages:           []api.Message{{Role: "user", Content: "use a tool"}},
		DisableAutoCompaction: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(compactor.requests) != 0 {
		t.Fatalf("compactor was called %d times with auto-compaction disabled", len(compactor.requests))
	}
	if client.calls != 2 {
		t.Fatalf("client calls = %d, want the run to continue after tool results", client.calls)
	}
	if got := result.Messages[len(result.Messages)-1].Content; got != "done without compact" {
		t.Fatalf("final response = %q", got)
	}
}

func TestSessionStopsWhenCompactedHistoryStillExceedsContext(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("value", "hello")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "echo_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "should not run"}}},
		},
	}
	registry := &Registry{}
	registry.Register(staticTool{})
	events := &recordingEventSink{}
	compactor := &oversizedCompactor{}
	session := &Session{
		Client:        client,
		EventSinks:    []EventSink{events},
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor:     compactor,
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
		Options:     map[string]any{"num_ctx": 512},
	})
	if err == nil {
		t.Fatal("expected post-compaction context error")
	}
	if !strings.Contains(err.Error(), "still too large after compaction") || !strings.Contains(err.Error(), "fresh request") {
		t.Fatalf("error = %q, want actionable post-compaction guidance", err.Error())
	}
	if result == nil {
		t.Fatal("expected partial result with compacted messages")
	}
	if client.calls != 1 || len(client.requests) != 1 {
		t.Fatalf("client calls = %d requests = %d, want no request after oversized compaction", client.calls, len(client.requests))
	}
	if len(compactor.requests) != 1 {
		t.Fatalf("compactor requests = %d, want 1", len(compactor.requests))
	}
	if !hasEventType(events.events, EventCompacted) {
		t.Fatalf("events missing compacted event: %#v", events.events)
	}
	if !hasEventType(events.events, EventError) {
		t.Fatalf("events missing post-compaction error: %#v", events.events)
	}
	if len(result.Messages) == 0 || !strings.Contains(result.Messages[len(result.Messages)-1].Content, "Conversation summary:") {
		t.Fatalf("result should retain compacted summary messages: %#v", result.Messages)
	}
}

func TestSessionContextCapsToolResultBeforeCompaction(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "large_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(largeTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor: &SimpleCompactor{Client: nil, Options: CompactionOptions{
			ContextWindowTokens: 100,
			Threshold:           0.8,
		}},
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	content := result.Messages[2].Content
	if !strings.Contains(content, "[tool output truncated: ") ||
		!strings.Contains(content, "Use a narrower command, line range, or search query") {
		t.Fatalf("tool content missing truncation marker: %q", content)
	}
	if xCount := strings.Count(content, "x"); xCount >= maxToolResultRunes {
		t.Fatalf("context-capped content x count = %d, want less than hard cap", xCount)
	}
	if client.requests[1].Messages[2].Content != content {
		t.Fatalf("second model request did not use context-capped tool content")
	}
}

func TestSessionEmitsAutoCompactionActivityEvents(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "large_tool",
						Arguments: args,
					},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "summary"}, Metrics: api.Metrics{EvalCount: 7}}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(largeTool{})
	events := &recordingEventSink{}
	session := &Session{
		Client:        client,
		EventSinks:    []EventSink{events},
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor: &SimpleCompactor{Client: client, Options: CompactionOptions{
			ContextWindowTokens: 300,
			Threshold:           0.3,
		}},
	}

	if _, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	}); err != nil {
		t.Fatal(err)
	}

	if !hasEventType(events.events, EventCompactionStarted) {
		t.Fatalf("events missing compaction start: %#v", events.events)
	}
	if !hasEventWithTokens(events.events, EventCompactionProgress, 7) {
		t.Fatalf("events missing compaction progress tokens: %#v", events.events)
	}
	if !hasEventType(events.events, EventCompacted) {
		t.Fatalf("events missing compacted event: %#v", events.events)
	}
}

func TestSessionForcesCompactionWhenToolOutputOmitted(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{{
				Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID:       "call-1",
					Function: api.ToolCallFunction{Name: "large_tool", Arguments: args},
				}}},
			}},
			{{Message: api.Message{Role: "assistant", Content: "summary"}}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(largeTool{})
	compactor := &recordingCompactor{}
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor:     compactor,
	}

	// A tiny context window leaves no room for the tool result, so it is
	// fully omitted and compaction must be forced in the same step.
	if _, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		Options:     map[string]any{"num_ctx": 64},
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	}); err != nil {
		t.Fatal(err)
	}

	forced := 0
	for _, req := range compactor.requests {
		if req.Force {
			forced++
		}
	}
	if forced == 0 {
		t.Fatalf("compaction was never forced after the tool output was omitted: %#v", compactor.requests)
	}
}

func TestOmittedToolResultKeepsSpillPointer(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	session := &Session{Compactor: &SimpleCompactor{Options: CompactionOptions{ContextWindowTokens: 64}}}
	session.Compactor.(*SimpleCompactor).Options.Threshold = 0.9

	content := strings.Repeat("payload line\n", 4000)
	msg := session.toolMessageForContext("bash", "call-1", content, RunOptions{}, 0)

	if !strings.Contains(msg.Content, "output omitted because the context is full") {
		t.Fatalf("expected omission marker, got %q", msg.Content[:200])
	}
	if !strings.Contains(msg.Content, "saved at:") {
		t.Fatalf("omitted tool result lost the spill pointer: %q", msg.Content)
	}
	path := msg.Content[strings.LastIndex(msg.Content, "saved at: ")+len("saved at: "):]
	path = strings.TrimSpace(strings.SplitN(path, " ", 2)[0])
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("spill file %q missing: %v", path, err)
	}
}

func TestSessionTruncatesSeededToolMessagesBeforeHistory(t *testing.T) {
	largeContent := strings.Repeat("x", maxToolResultRunes+100)
	client := &fakeClient{
		responses: [][]api.ChatResponse{{
			{Message: api.Message{Role: "assistant", Content: "done"}},
		}},
	}
	session := &Session{
		Client: client,
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID: "chat-1",
		Model:  "model",
		NewMessages: []api.Message{
			{Role: "user", Content: "use seeded tool"},
			{Role: "tool", ToolName: "example_tool", ToolCallID: "call-1", Content: largeContent},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Messages) < 2 {
		t.Fatalf("messages = %#v", result.Messages)
	}
	content := result.Messages[1].Content
	if !strings.Contains(content, "[tool output truncated: showing first ~") ||
		!strings.Contains(content, "omitted ~25 tokens") {
		t.Fatalf("seeded tool content missing truncation marker: %q", content)
	}
	requestContent := client.requests[0].Messages[1].Content
	if !strings.Contains(requestContent, "[tool output truncated: showing first ~") {
		t.Fatalf("model request did not use capped seeded tool content: %q", requestContent)
	}
	if strings.Count(requestContent, "x") > maxToolResultRunes {
		t.Fatalf("request seeded tool content x count = %d, want at most %d", strings.Count(requestContent, "x"), maxToolResultRunes)
	}
}

func TestSessionPreflightRejectsOversizedFirstRequest(t *testing.T) {
	client := &fakeClient{
		responses: [][]api.ChatResponse{{
			{Message: api.Message{Role: "assistant", Content: "should not run"}},
		}},
	}
	events := &recordingEventSink{}
	session := &Session{
		Client:     client,
		EventSinks: []EventSink{events},
		Compactor: &SimpleCompactor{Client: nil, Options: CompactionOptions{
			ContextWindowTokens: 128,
		}},
	}

	_, err := session.Run(context.Background(), RunOptions{
		ChatID:       "chat-1",
		Model:        "model",
		SystemPrompt: strings.Repeat("system instructions ", 200),
		NewMessages:  []api.Message{{Role: "user", Content: "hello"}},
	})
	if err == nil {
		t.Fatal("expected preflight context error")
	}
	if !strings.Contains(err.Error(), "Reduce the system prompt or message history") || !strings.Contains(err.Error(), "compact the conversation") {
		t.Fatalf("error = %q, want actionable prompt guidance", err.Error())
	}
	if len(client.requests) != 0 {
		t.Fatalf("chat requests = %d, want none before preflight passes", len(client.requests))
	}
	if !hasEventType(events.events, EventError) {
		t.Fatalf("events missing error: %#v", events.events)
	}
}

func TestSessionPreflightIgnoresRawImageBytes(t *testing.T) {
	client := &fakeClient{
		responses: [][]api.ChatResponse{{
			{Message: api.Message{Role: "assistant", Content: "image received"}},
		}},
	}
	session := &Session{
		Client: client,
		Compactor: &SimpleCompactor{Client: nil, Options: CompactionOptions{
			ContextWindowTokens: 128,
		}},
	}

	image := make(api.ImageData, 64*1024)
	result, err := session.Run(context.Background(), RunOptions{
		ChatID: "chat-1",
		Model:  "model",
		NewMessages: []api.Message{{
			Role:    "user",
			Content: "describe this image",
			Images:  []api.ImageData{image},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("chat requests = %d, want 1", len(client.requests))
	}
	if got := client.requests[0].Messages[0].Images; len(got) != 1 || len(got[0]) != len(image) {
		t.Fatalf("request images = %#v, want original image payload", got)
	}
	if len(result.Messages) == 0 || result.Messages[len(result.Messages)-1].Content != "image received" {
		t.Fatalf("result messages = %#v", result.Messages)
	}
}

func TestSessionFreezesBatchToolWorkingDirAfterApproval(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	setArgs := api.NewToolCallFunctionArguments()
	setArgs.Set("mode", "set")
	setArgs.Set("path", "sub")
	echoArgs := api.NewToolCallFunctionArguments()
	echoArgs.Set("mode", "echo")

	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{
					{
						ID: "call-1",
						Function: api.ToolCallFunction{
							Name:      "cwd_tool",
							Arguments: setArgs,
						},
					},
					{
						ID: "call-2",
						Function: api.ToolCallFunction{
							Name:      "cwd_tool",
							Arguments: echoArgs,
						},
					},
				}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}
	registry := &Registry{}
	registry.Register(cwdTestTool{})
	prompter := &recordingApprovalPrompter{results: []Approval{{Allow: true}}}
	session := &Session{
		Client:           client,
		Tools:            registry,
		ApprovalPrompter: prompter,
		WorkingDir:       root,
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use cwd"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(root, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	approvedRoot := root
	if len(prompter.requests) != 1 {
		t.Fatalf("approval requests = %d, want 1", len(prompter.requests))
	}
	if prompter.requests[0].WorkingDir != approvedRoot {
		t.Fatalf("approval cwd = %q, want %q", prompter.requests[0].WorkingDir, approvedRoot)
	}
	if session.WorkingDir != want {
		t.Fatalf("session cwd = %q, want %q", session.WorkingDir, want)
	}
	if result.WorkingDir != want {
		t.Fatalf("result cwd = %q, want %q", result.WorkingDir, want)
	}
	if result.Messages[2].Content != "changed" {
		t.Fatalf("cwd change tool content = %q, want unchanged output", result.Messages[2].Content)
	}
	if result.Messages[3].Content != approvedRoot {
		t.Fatalf("second tool saw cwd %q, want approved cwd %q", result.Messages[3].Content, approvedRoot)
	}
}

func TestSessionAllowsToolWorkingDirOutsideInitialDir(t *testing.T) {
	root := t.TempDir()
	escapeArgs := api.NewToolCallFunctionArguments()
	escapeArgs.Set("mode", "escape")
	echoArgs := api.NewToolCallFunctionArguments()
	echoArgs.Set("mode", "echo")

	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{
					{
						ID: "call-1",
						Function: api.ToolCallFunction{
							Name:      "cwd_tool",
							Arguments: escapeArgs,
						},
					},
					{
						ID: "call-2",
						Function: api.ToolCallFunction{
							Name:      "cwd_tool",
							Arguments: echoArgs,
						},
					},
				}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}
	registry := &Registry{}
	registry.Register(cwdTestTool{})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		WorkingDir:    root,
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use cwd"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Dir(root))
	if err != nil {
		t.Fatal(err)
	}
	approvedRoot := root
	if session.WorkingDir != want {
		t.Fatalf("session cwd = %q, want %q", session.WorkingDir, want)
	}
	if result.Messages[2].Content != "escaped" {
		t.Fatalf("escape tool content = %q, want unchanged output", result.Messages[2].Content)
	}
	if result.Messages[3].Content != approvedRoot {
		t.Fatalf("second tool saw cwd %q, want original cwd %q", result.Messages[3].Content, approvedRoot)
	}
}

func TestSessionDeniesWithoutApprovalPrompter(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	echoArgs := api.NewToolCallFunctionArguments()
	echoArgs.Set("value", "should not run")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{
					{
						ID: "call-1",
						Function: api.ToolCallFunction{
							Name:      "approval_tool",
							Arguments: args,
						},
					},
					{
						ID: "call-2",
						Function: api.ToolCallFunction{
							Name:      "echo_tool",
							Arguments: echoArgs,
						},
					},
				}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}
	called := false
	registry := &Registry{}
	registry.Register(approvalTestTool{called: &called})
	registry.Register(staticTool{})
	session := &Session{
		Client: client,
		Tools:  registry,
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if called {
		t.Fatal("tool executed despite denied approval")
	}
	if client.calls != 1 {
		t.Fatalf("client calls = %d, want 1 after denial", client.calls)
	}
	if len(result.Messages) != 4 {
		t.Fatalf("messages = %#v", result.Messages)
	}
	if result.Messages[2].Role != "tool" || result.Messages[2].ToolCallID != "call-1" {
		t.Fatalf("denial tool message = %#v", result.Messages[2])
	}
	if result.Messages[2].Content == "" || result.Messages[2].Content == "approved" || result.Messages[2].Content == "tool says hello" {
		t.Fatalf("tool denial content = %q", result.Messages[2].Content)
	}
	if result.Messages[3].Role != "tool" || result.Messages[3].ToolCallID != "call-2" {
		t.Fatalf("second denial tool message = %#v", result.Messages[3])
	}
	if result.Messages[3].Content == "" || result.Messages[3].Content == "tool says hello" {
		t.Fatalf("second denial content = %q", result.Messages[3].Content)
	}
}

func TestSessionPromptsOnceForApprovalBatch(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{
					{
						ID: "call-1",
						Function: api.ToolCallFunction{
							Name:      "approval_tool",
							Arguments: args,
						},
					},
					{
						ID: "call-2",
						Function: api.ToolCallFunction{
							Name:      "approval_tool",
							Arguments: args,
						},
					},
				}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}
	called := false
	registry := &Registry{}
	registry.Register(approvalTestTool{called: &called})
	prompter := &recordingApprovalPrompter{
		results: []Approval{{Reason: "denied"}},
	}
	session := &Session{
		Client:           client,
		Tools:            registry,
		ApprovalPrompter: prompter,
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use tools"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(prompter.requests) != 1 {
		t.Fatalf("approval prompts = %d, want 1", len(prompter.requests))
	}
	if len(prompter.requests[0].Calls) != 2 {
		t.Fatalf("approval calls = %#v, want both tool calls", prompter.requests[0].Calls)
	}
	if called {
		t.Fatal("tool ran despite denied approval")
	}
	if client.calls != 1 {
		t.Fatalf("client calls = %d, want 1 after denial", client.calls)
	}
	if len(result.Messages) != 4 || result.Messages[2].Role != "tool" || result.Messages[3].Role != "tool" {
		t.Fatalf("messages = %#v", result.Messages)
	}
}

func TestSessionRunsFullApprovedToolBatchBeforeNextModelStep(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{
					{
						ID: "call-1",
						Function: api.ToolCallFunction{
							Name:      "approval_tool",
							Arguments: args,
						},
					},
					{
						ID: "call-2",
						Function: api.ToolCallFunction{
							Name:      "approval_tool",
							Arguments: args,
						},
					},
				}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}
	registry := &Registry{}
	registry.Register(approvalTestTool{})
	prompter := &recordingApprovalPrompter{
		results: []Approval{{Allow: true}},
	}
	events := &recordingEventSink{}
	session := &Session{
		Client:           client,
		Tools:            registry,
		ApprovalPrompter: prompter,
		EventSinks:       []EventSink{events},
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use tools"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if client.calls != 2 {
		t.Fatalf("client calls = %d, want second model step only after tool batch", client.calls)
	}
	if len(result.Messages) != 5 {
		t.Fatalf("messages = %#v, want user, assistant tool calls, two tool results, final assistant", result.Messages)
	}
	if result.Messages[2].Role != "tool" || result.Messages[2].ToolCallID != "call-1" {
		t.Fatalf("first tool result = %#v", result.Messages[2])
	}
	if result.Messages[3].Role != "tool" || result.Messages[3].ToolCallID != "call-2" {
		t.Fatalf("second tool result = %#v", result.Messages[3])
	}
	if result.Messages[4].Role != "assistant" || result.Messages[4].Content != "done" {
		t.Fatalf("final assistant = %#v", result.Messages[4])
	}

	var finishedBeforeDelta []string
	for _, event := range events.events {
		if event.Type == EventMessageDelta && event.Content == "done" {
			break
		}
		if event.Type == EventToolFinished {
			finishedBeforeDelta = append(finishedBeforeDelta, event.ToolCallID)
		}
	}
	if strings.Join(finishedBeforeDelta, ",") != "call-1,call-2" {
		t.Fatalf("tool finishes before final model delta = %#v, want full batch before model", finishedBeforeDelta)
	}
}

func TestSessionAllowAllApprovalSkipsFuturePrompts(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "approval_tool",
						Arguments: args,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-2",
					Function: api.ToolCallFunction{
						Name:      "approval_tool",
						Arguments: args,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done again"}},
			},
		},
	}
	registry := &Registry{}
	registry.Register(approvalTestTool{})
	prompter := &recordingApprovalPrompter{
		results: []Approval{{AllowAll: true}},
	}
	session := &Session{
		Client:           client,
		Tools:            registry,
		ApprovalPrompter: prompter,
	}

	for range 2 {
		if _, err := session.Run(context.Background(), RunOptions{
			Model:       "model",
			NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !session.ApprovalState.AllGranted() {
		t.Fatal("session did not remember allow all")
	}
	if len(prompter.requests) != 1 {
		t.Fatalf("approval prompts = %d, want 1", len(prompter.requests))
	}
}

func TestSessionAllowToolApprovalSkipsFuturePromptForSameTool(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "approval_tool",
						Arguments: args,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-2",
					Function: api.ToolCallFunction{
						Name:      "approval_tool",
						Arguments: args,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done again"}},
			},
		},
	}
	registry := &Registry{}
	registry.Register(approvalTestTool{})
	prompter := &recordingApprovalPrompter{
		results: []Approval{{AllowScopes: []string{"approval_tool"}}},
	}
	session := &Session{
		Client:           client,
		Tools:            registry,
		ApprovalPrompter: prompter,
	}

	for range 2 {
		if _, err := session.Run(context.Background(), RunOptions{
			Model:       "model",
			NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if session.ApprovalState.AllGranted() {
		t.Fatal("allowing one tool enabled full access")
	}
	if !session.ApprovalState.Allows("approval_tool") {
		t.Fatal("approval_tool scope was not saved")
	}
	if len(prompter.requests) != 1 {
		t.Fatalf("approval prompts = %d, want 1", len(prompter.requests))
	}
}

func TestSessionAllowShellApprovalScopesToExactCommand(t *testing.T) {
	pwdArgs := api.NewToolCallFunctionArguments()
	pwdArgs.Set("command", "pwd")
	lsArgs := api.NewToolCallFunctionArguments()
	lsArgs.Set("command", "ls")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "bash",
						Arguments: pwdArgs,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-2",
					Function: api.ToolCallFunction{
						Name:      "bash",
						Arguments: pwdArgs,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done again"}},
			},
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-3",
					Function: api.ToolCallFunction{
						Name:      "bash",
						Arguments: lsArgs,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done finally"}},
			},
		},
	}
	registry := &Registry{}
	registry.Register(namedApprovalTestTool{name: "bash"})
	prompter := &recordingApprovalPrompter{
		results: []Approval{
			{AllowScopes: []string{toolApprovalScope(namedApprovalTestTool{name: "bash"}, "bash", map[string]any{"command": "pwd"})}},
			{Allow: true},
		},
	}
	session := &Session{
		Client:           client,
		Tools:            registry,
		ApprovalPrompter: prompter,
	}

	for range 3 {
		if _, err := session.Run(context.Background(), RunOptions{
			Model:       "model",
			NewMessages: []api.Message{{Role: "user", Content: "use a command"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	if !session.ApprovalState.Allows("bash\x00pwd") {
		t.Fatal("pwd command scope was not saved")
	}
	if session.ApprovalState.Allows("bash") || session.ApprovalState.Allows("bash\x00ls") {
		t.Fatal("shell approval was too broad")
	}
	if len(prompter.requests) != 2 {
		t.Fatalf("approval prompts = %d, want first pwd and later ls", len(prompter.requests))
	}
	if got := prompter.requests[0].Calls[0].ApprovalScope; got != "bash\x00pwd" {
		t.Fatalf("first approval scope = %q, want pwd command scope", got)
	}
	if got := prompter.requests[1].Calls[0].ApprovalScope; got != "bash\x00ls" {
		t.Fatalf("second approval scope = %q, want ls command scope", got)
	}
}

func TestSessionAllowAllToolsExecutesApprovalTool(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID: "call-1",
					Function: api.ToolCallFunction{
						Name:      "approval_tool",
						Arguments: args,
					},
				}}}},
			},
			{
				{Message: api.Message{Role: "assistant", Content: "done"}},
			},
		},
	}
	called := false
	registry := &Registry{}
	registry.Register(approvalTestTool{called: &called})
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use a tool"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("tool did not execute")
	}
	if result.Messages[2].Content != "approved" {
		t.Fatalf("tool content = %q, want approved", result.Messages[2].Content)
	}
}

func TestUpsertToolCalls(t *testing.T) {
	partial := []api.ToolCall{{ID: "a", Function: api.ToolCallFunction{Index: 0, Name: "write"}}}
	full := []api.ToolCall{{ID: "a", Function: api.ToolCallFunction{Index: 0, Name: "write"}}, {ID: "b", Function: api.ToolCallFunction{Index: 1, Name: "edit"}}}

	// First chunk: both calls are new.
	merged, fresh := upsertToolCalls(nil, partial)
	if len(merged) != 1 || len(fresh) != 1 {
		t.Fatalf("first merge = %d merged / %d fresh", len(merged), len(fresh))
	}

	// Second chunk: same ID replaces in place, only the new call is fresh.
	merged, fresh = upsertToolCalls(merged, full)
	if len(merged) != 2 || len(fresh) != 1 || fresh[0].ID != "b" {
		t.Fatalf("second merge = %d merged / fresh=%v", len(merged), fresh)
	}

	// Third chunk: everything known -> no fresh calls.
	merged, fresh = upsertToolCalls(merged, full)
	if len(merged) != 2 || len(fresh) != 0 {
		t.Fatalf("third merge = %d merged / fresh=%v", len(merged), fresh)
	}

	// Calls without IDs dedupe by index only: partial names must merge.
	partialName := []api.ToolCall{{Function: api.ToolCallFunction{Index: 0, Name: "wri"}}}
	fullName := []api.ToolCall{{Function: api.ToolCallFunction{Index: 0, Name: "write"}}}
	merged, fresh = upsertToolCalls(partialName, fullName)
	if len(merged) != 1 || len(fresh) != 0 || merged[0].Function.Name != "write" {
		t.Fatalf("partial-name merge = %#v / fresh=%v", merged, fresh)
	}

	noID := []api.ToolCall{{Function: api.ToolCallFunction{Index: 0, Name: "write"}}}
	_, fresh = upsertToolCalls(noID, noID)
	if len(fresh) != 0 {
		t.Fatalf("no-ID duplicate reported fresh: %v", fresh)
	}
}

// --- pre-compaction warning (model-facing) ----------------------------------

type newContextStubTool struct{}

func (newContextStubTool) Name() string        { return "new_context" }
func (newContextStubTool) Description() string { return "stub" }
func (newContextStubTool) Schema() api.ToolFunction {
	return api.ToolFunction{Name: "new_context", Parameters: api.ToolFunctionParameters{Type: "object"}}
}
func (newContextStubTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	return ToolResult{Content: "stub", ResetContext: "handover context"}, nil
}

// fakeWarnCompactor lets tests control when compaction is due without real
// threshold math: compactWhen makes autoCompactionTrigger fire once the dialog
// contains a marker string (simulating the prompt crossing the threshold).
type fakeWarnCompactor struct {
	compactWhen  string
	compacted    bool
	windowTokens int
	requests     []CompactionRequest
}

func (c *fakeWarnCompactor) MaybeCompact(_ context.Context, req CompactionRequest) (CompactionResult, error) {
	c.requests = append(c.requests, req)
	if !c.compacted {
		return CompactionResult{Messages: req.Messages, Due: true}, nil
	}
	summary := CompactionSummaryMessages("fake summary", req.ContinueTask)
	return CompactionResult{Messages: summary, Compacted: true, Due: true, Summary: "fake summary"}, nil
}
func (c *fakeWarnCompactor) ContextWindowTokens(options map[string]any) int {
	return ResolveContextWindowTokens(options, c.windowTokens)
}
func (c *fakeWarnCompactor) Threshold() float64              { return 0.85 }
func (c *fakeWarnCompactor) ThresholdForContext(int) float64 { return 0.85 }
func (c *fakeWarnCompactor) ShouldCompact(req CompactionRequest) (string, bool) {
	if c.compactWhen == "" {
		return "", false
	}
	for _, msg := range req.Messages {
		if strings.Contains(msg.Content, c.compactWhen) {
			return "due", true
		}
	}
	return "", false
}

func TestPreCompactionWarningInjectedAsUserMessage(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "1")
	registry := &Registry{}
	registry.Register(newContextStubTool{})
	compactor := &fakeWarnCompactor{}
	session := &Session{Tools: registry, Compactor: compactor}

	msgs := []api.Message{{Role: "user", Content: strings.Repeat("word ", 25000)}}
	opts := RunOptions{Model: "model", Options: map[string]any{"num_ctx": 32768}}

	got, _, warnSent, err := session.maybeCompact(context.Background(), "run-1", opts, msgs, api.ChatResponse{}, 0, false, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !warnSent {
		t.Fatal("warning not sent although prompt crossed the warning line")
	}
	last := got[len(got)-1]
	if last.Role != "user" {
		t.Fatalf("warning must be a user message, got role %q", last.Role)
	}
	if !strings.Contains(last.Content, "new_context") {
		t.Fatalf("warning missing new_context offer: %q", last.Content)
	}
	if len(compactor.requests) != 0 {
		t.Fatal("compaction must not run in the same step as the warning")
	}
}

func TestPreCompactionWarningOmittedToolOfferWithoutTool(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "1")
	registry := &Registry{} // no new_context registered
	compactor := &fakeWarnCompactor{}
	session := &Session{Tools: registry, Compactor: compactor}

	msgs := []api.Message{{Role: "user", Content: strings.Repeat("word ", 25000)}}
	opts := RunOptions{Model: "model", Options: map[string]any{"num_ctx": 32768}}

	got, _, warnSent, err := session.maybeCompact(context.Background(), "run-1", opts, msgs, api.ChatResponse{}, 0, false, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !warnSent {
		t.Fatal("warning must be delivered to the model even without the new_context tool")
	}
	last := got[len(got)-1]
	if strings.Contains(last.Content, "new_context") {
		t.Fatalf("tool offer leaked without the tool: %q", last.Content)
	}
	if !strings.Contains(last.Content, "compaction") {
		t.Fatalf("short notice missing: %q", last.Content)
	}
}

func TestPreCompactionWarningSentOnlyOnce(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "1")
	registry := &Registry{}
	registry.Register(newContextStubTool{})
	compactor := &fakeWarnCompactor{}
	session := &Session{Tools: registry, Compactor: compactor}

	warning := preCompactionWarningMessage(true)
	msgs := []api.Message{{Role: "user", Content: strings.Repeat("word ", 25000)}, warning}
	opts := RunOptions{Model: "model", Options: map[string]any{"num_ctx": 32768}}

	_, _, warnSent, err := session.maybeCompact(context.Background(), "run-1", opts, msgs, api.ChatResponse{}, 0, false, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if warnSent {
		t.Fatal("warning re-sent although it is already in the dialog")
	}
}

func TestPreCompactionWarningNotDueBelowMargin(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "1")
	registry := &Registry{}
	registry.Register(newContextStubTool{})
	compactor := &fakeWarnCompactor{}
	session := &Session{Tools: registry, Compactor: compactor}

	// Tiny prompt, big window: nowhere near threshold−margin.
	msgs := []api.Message{{Role: "user", Content: "hi"}}
	opts := RunOptions{Model: "model", Options: map[string]any{"num_ctx": 32768}}

	got, _, warnSent, err := session.maybeCompact(context.Background(), "run-1", opts, msgs, api.ChatResponse{}, 0, false, "", false)
	if err != nil {
		t.Fatal(err)
	}
	if warnSent {
		t.Fatal("warning sent although the prompt is far below the warning line")
	}
	if len(got) != len(msgs) {
		t.Fatal("messages must be untouched below the warning line")
	}
}

func TestPreCompactionWarningRespectsEnvToggle(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "0")
	registry := &Registry{}
	registry.Register(newContextStubTool{})
	session := &Session{Tools: registry}
	if session.newContextToolAvailable() {
		t.Fatal("tool available with toggle off")
	}
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "1")
	if !session.newContextToolAvailable() {
		t.Fatal("tool not available with toggle on")
	}
}

// Run-level check: after the warning is injected with no tool batch pending,
// the loop must hand control back to the model instead of finishing.
func TestSessionPreCompactionWarningReturnsToModel(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_COMPACT_NEW_CONTEXT_HINT", "1")
	args := api.NewToolCallFunctionArguments()
	args.Set("message", "keep working with paths in /tmp")
	client := &fakeClient{
		responses: [][]api.ChatResponse{
			// Round 1: plain answer (no tools) → warning window opens.
			{{Message: api.Message{Role: "assistant", Content: "working..."}}},
			// Round 2 (after warning): model calls new_context → reset.
			{{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
				ID: "call-1", Function: api.ToolCallFunction{Name: "new_context", Arguments: args},
			}}}}},
			{{Message: api.Message{Role: "assistant", Content: "done"}}},
		},
	}
	registry := &Registry{}
	registry.Register(newContextStubTool{})
	// Due compaction would fire once the marker is in the dialog; the warning
	// must preempt it because the prompt is already past the warning line.
	compactor := &fakeWarnCompactor{compactWhen: preCompactionWarningMarker}
	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
		Compactor:     compactor,
	}

	// Prompt above the warning line (threshold 32768*0.85=27852, line ≈19660)
	// but below the hard threshold so preflight passes: ≈25k tokens.
	big := strings.Repeat("word ", 20000)
	result, err := session.Run(context.Background(), RunOptions{
		Model:       "model",
		Options:     map[string]any{"num_ctx": 32768},
		NewMessages: []api.Message{{Role: "user", Content: big}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(compactor.requests) != 0 {
		t.Fatalf("compaction ran before the model saw the warning: %d requests", len(compactor.requests))
	}
	foundWarning := false
	for _, msg := range result.Messages {
		if isPreCompactionWarning(msg) {
			foundWarning = true
		}
	}
	if !foundWarning {
		t.Fatal("warning message missing from the run result")
	}
	if result.ResetContext == "" {
		t.Fatal("model did not get a chance to call new_context (no reset)")
	}
}

// hibernateToolStub is a tool that asks for hibernation (the hibernate tool's
// contract): the run must stop and the result must carry the wake prompt.
type hibernateToolStub struct{}

func (hibernateToolStub) Name() string { return "hibernate_stub" }

func (hibernateToolStub) Description() string { return "stub" }

func (hibernateToolStub) Schema() api.ToolFunction {
	return api.ToolFunction{Name: "hibernate_stub"}
}

func (hibernateToolStub) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	return ToolResult{
		Content: "hibernating",
		Hibernate: &ToolHibernate{
			ID:         "20261206-153600-123456",
			Message:    "resume task",
			WakePrompt: "[hibernate wake 20261206-153600-123456] resume task",
		},
	}, nil
}

func TestSessionHibernateStopsRunWithWakePrompt(t *testing.T) {
	args := api.NewToolCallFunctionArguments()

	client := &fakeClient{
		responses: [][]api.ChatResponse{
			{
				{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
					ID:       "call-1",
					Function: api.ToolCallFunction{Name: "hibernate_stub", Arguments: args},
				}}}},
			},
		},
	}

	registry := &Registry{}
	registry.Register(hibernateToolStub{})

	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}

	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "hibernate"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The run stopped right after the tool: only the tool call + tool result.
	if client.calls != 1 {
		t.Fatalf("client calls = %d, want 1 (run must stop after hibernate)", client.calls)
	}
	if result.HibernateWakePrompt != "[hibernate wake 20261206-153600-123456] resume task" {
		t.Fatalf("HibernateWakePrompt = %q", result.HibernateWakePrompt)
	}
	if result.ResetContext != "" {
		t.Fatalf("ResetContext should stay empty: %q", result.ResetContext)
	}
}

// imageTool returns one image per Execute, like view_image does.
type imageTestTool struct{}

func (imageTestTool) Name() string        { return "img_tool" }
func (imageTestTool) Description() string { return "returns an image" }
func (imageTestTool) Schema() api.ToolFunction {
	return api.ToolFunction{Name: "img_tool", Description: "returns an image"}
}
func (imageTestTool) RequiresApproval(map[string]any) bool { return false }
func (imageTestTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	return ToolResult{Content: "image loaded", Images: []api.ImageData{{1, 2, 3}}}, nil
}

// The image flood guard must keep images only on the newest N image-bearing
// messages; older ones lose their images and get a text marker instead.
func TestSessionPrunesOldImagesAfterToolBatches(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "2")

	client := &fakeClient{}
	rounds := 4
	responses := make([][]api.ChatResponse, 0, rounds+1)
	for i := range rounds {
		callID := fmt.Sprintf("call-%d", i)
		args := api.NewToolCallFunctionArguments()
		call := api.ToolCall{ID: callID, Function: api.ToolCallFunction{Name: "img_tool", Arguments: args}}
		chunks := []api.ChatResponse{{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{call}}}}
		responses = append(responses, chunks)
	}
	finalChunks := []api.ChatResponse{{Message: api.Message{Role: "assistant", Content: "done"}}}
	responses = append(responses, finalChunks)
	client.responses = responses

	registry := &Registry{}
	registry.Register(imageTestTool{})

	session := &Session{Client: client, Tools: registry, ApprovalState: approvalStateForTest(true, nil)}
	result, err := session.Run(context.Background(), RunOptions{ChatID: "chat-1", Model: "model", NewMessages: []api.Message{{Role: "user", Content: "look at images"}}})
	if err != nil {
		t.Fatal(err)
	}

	totalImages, marked := 0, 0
	for _, msg := range result.Messages {
		if len(msg.Images) > 0 {
			totalImages++
		}
		if strings.Contains(msg.Content, droppedImageMarker) && len(msg.Images) == 0 {
			marked++
		}
	}
	if totalImages != 2 {
		t.Fatalf("history images = %d, want 2 (cap=2)", totalImages)
	}
	if marked < rounds-2 {
		t.Fatalf("marked dropped image messages = %d, want >= %d", marked, rounds-2)
	}

	lastReq := client.requests[len(client.requests)-1]
	reqImages := 0
	for _, msg := range lastReq.Messages {
		if len(msg.Images) > 0 {
			reqImages++
		}
	}
	if reqImages != 2 {
		t.Fatalf("last request images = %d, want 2", reqImages)
	}
}

func TestMaxHistoryImagesEnvOverride(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "")
	if got := maxHistoryImages(); got != defaultMaxHistoryImages {
		t.Fatalf("default cap = %d, want %d", got, defaultMaxHistoryImages)
	}
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "42")
	if got := maxHistoryImages(); got != 42 {
		t.Fatalf("env cap = %d, want 42", got)
	}
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "garbage")
	if got := maxHistoryImages(); got != defaultMaxHistoryImages {
		t.Fatalf("invalid env cap = %d, want default %d", got, defaultMaxHistoryImages)
	}
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "0")
	if got := maxHistoryImages(); got != 0 {
		t.Fatalf("zero cap = %d, want 0 (pruning disabled)", got)
	}
}

func TestPruneRunHistoryImagesKeepsNewest(t *testing.T) {
	s := &Session{}
	msgs := make([]api.Message, 10)
	for i := range msgs {
		if i%2 == 0 {
			msgs[i] = api.Message{Role: "user", Content: fmt.Sprintf("img %d", i), Images: []api.ImageData{{byte(i)}}}
		} else {
			msgs[i] = api.Message{Role: "assistant", Content: fmt.Sprintf("a%d", i)}
		}
	}
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "2")
	out := s.pruneRunHistoryImages(RunOptions{}, msgs)
	imgCount, marked := 0, 0
	for _, m := range out {
		if len(m.Images) > 0 {
			imgCount++
		}
		if strings.Contains(m.Content, droppedImageMarker) {
			marked++
		}
	}
	if imgCount != 2 || marked != 3 {
		t.Fatalf("imgCount=%d marked=%d, want 2/3", imgCount, marked)
	}
	// Original messages must not be mutated (slice header copy only).
	if len(msgs[0].Images) == 0 {
		t.Fatal("prune mutated the input slice")
	}
}

func TestPruneRunHistoryImagesDisabledByZero(t *testing.T) {
	s := &Session{}
	msgs := []api.Message{
		{Role: "user", Content: "a", Images: []api.ImageData{{1}}},
		{Role: "user", Content: "b", Images: []api.ImageData{{2}}},
	}
	t.Setenv("OLLAMA_AGENT_MAX_HISTORY_IMAGES", "0")
	out := s.pruneRunHistoryImages(RunOptions{}, msgs)
	if len(out[0].Images) == 0 || len(out[1].Images) == 0 {
		t.Fatal("cap=0 must disable pruning entirely")
	}
}
