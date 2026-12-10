package chat

import (
	"strings"
	"testing"
	"time"

	coreagent "github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

func TestApplyAgentEventStreamsAssistantContent(t *testing.T) {
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "hello"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: " world"})

	if len(m.entries) != 1 || m.entries[0].role != "assistant" || m.entries[0].content != "hello world" {
		t.Fatalf("entries = %#v", m.entries)
	}
	if len(m.liveMessages) != 1 || m.liveMessages[0].Content != "hello world" {
		t.Fatalf("live messages = %#v", m.liveMessages)
	}
}

func TestApplyAgentEventStreamsThinkingThenCollapsesOnAssistantOrTool(t *testing.T) {
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Thinking: "first "})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Thinking: "second", Tokens: 7})
	if len(m.entries) != 1 || m.entries[0].role != "thinking" || m.entries[0].content != "first second" {
		t.Fatalf("live thinking entry = %#v", m.entries)
	}
	if got := m.liveMessages[0].Thinking; got != "first second" {
		t.Fatalf("live message thinking = %q, want full streamed value", got)
	}
	// Default: thinking details are hidden (expanded=false), only status line shown.
	view := stripANSI(m.renderTranscript(100))
	if !strings.Contains(view, "Thinking ↓ 7 tokens") {
		t.Fatalf("live thinking status missing from transcript:\n%s", view)
	}
	if strings.Contains(view, "first second") {
		t.Fatalf("thinking content should be hidden by default:\n%s", view)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "answer"})
	if m.entries[0].status != "done" || m.entries[0].expanded {
		t.Fatalf("assistant content should collapse thinking: %#v", m.entries[0])
	}
	collapsed := stripANSI(m.renderTranscript(100))
	if !strings.Contains(collapsed, "Thought:") || strings.Contains(collapsed, "first second") {
		t.Fatalf("collapsed thinking should remain as a thought row without trace content:\n%s", collapsed)
	}
	if got := m.liveMessages[0].Thinking; got != "first second" {
		t.Fatalf("collapsing display must not change request history: %q", got)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Thinking: "tool plan"})
	if entry := m.entries[len(m.entries)-1]; entry.role != "thinking" || entry.content != "tool plan" {
		t.Fatalf("second thinking phase should contain only its own deltas: %#v", entry)
	}
	if got := m.liveMessages[0].Thinking; got != "first secondtool plan" {
		t.Fatalf("message history should retain both thinking phases exactly: %q", got)
	}
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash"})
	if entry := m.entries[len(m.entries)-2]; entry.role != "thinking" || entry.status != "done" || entry.expanded {
		t.Fatalf("tool transition should collapse thinking: %#v", entry)
	}
}

func TestApplyAgentEventDoesNotCreateThinkingEntryWithoutThinking(t *testing.T) {
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Tokens: 12})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "answer"})
	if len(m.entries) != 1 || m.entries[0].role != "assistant" {
		t.Fatalf("empty thinking event should not create a trace: %#v", m.entries)
	}
	if len(m.liveMessages) != 1 || m.liveMessages[0].Thinking != "" {
		t.Fatalf("empty thinking event should not alter message history: %#v", m.liveMessages)
	}
}

func TestApplyAgentEventPreservesCollapsedThoughtsAcrossToolGrouping(t *testing.T) {
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Thinking: "first plan", Tokens: 1})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "bash", Content: "one"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Thinking: "second plan", Tokens: 1})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-2", ToolName: "bash"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-2", ToolName: "bash", Content: "two"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-3", ToolName: "bash"})

	if len(m.entries) != 5 {
		t.Fatalf("entries = %#v, want two thought rows and three tool rows", m.entries)
	}
	for _, index := range []int{0, 2} {
		entry := m.entries[index]
		if entry.role != "thinking" || entry.status != "done" || entry.expanded {
			t.Fatalf("collapsed thought %d = %#v", index, entry)
		}
	}
	if transcript := stripANSI(m.renderTranscript(100)); strings.Count(transcript, "Thought") != 2 || strings.Contains(transcript, "alpha beta") {
		t.Fatalf("transcript should retain both thought rows without body content:\n%s", transcript)
	}
}

func TestApplyAgentEventTracksToolLifecycle(t *testing.T) {
	m := chatModel{running: true}
	args := map[string]any{"command": "pwd"}

	m.applyAgentEvent(coreagent.Event{
		Type:       coreagent.EventToolStarted,
		ToolCallID: "call-1",
		ToolName:   "bash",
		Args:       args,
	})
	m.applyAgentEvent(coreagent.Event{
		Type:       coreagent.EventToolFinished,
		ToolCallID: "call-1",
		ToolName:   "bash",
		Args:       args,
		Content:    "ok",
	})

	if len(m.entries) != 1 {
		t.Fatalf("entries = %#v", m.entries)
	}
	entry := m.entries[0]
	if entry.status != "done" || entry.content != "ok" || !strings.Contains(entry.label, "Bash") {
		t.Fatalf("tool entry = %#v", entry)
	}
	if line := stripANSI(toolStatusLine(entry)); line != `Bash("pwd")` {
		t.Fatalf("tool status line = %q, want command label", line)
	}
	if len(m.liveMessages) != 1 || m.liveMessages[0].Role != "tool" || m.liveMessages[0].Content != "ok" {
		t.Fatalf("live messages = %#v", m.liveMessages)
	}
}

func TestApplyAgentEventRendersDeniedCommandAsDenied(t *testing.T) {
	m := chatModel{running: true}
	args := map[string]any{"command": "pwd"}

	m.applyAgentEvent(coreagent.Event{
		Type:       coreagent.EventToolFinished,
		ToolStatus: coreagent.ToolStatusDenied,
		ToolCallID: "call-1",
		ToolName:   "bash",
		Args:       args,
		Content:    "Tool execution denied.",
		Error:      "Tool execution denied.",
	})

	if len(m.entries) != 1 {
		t.Fatalf("entries = %#v", m.entries)
	}
	entry := m.entries[0]
	if entry.status != "denied" {
		t.Fatalf("tool status = %q, want denied: %#v", entry.status, entry)
	}
	if line := stripANSI(toolStatusLine(entry)); line != `Bash("pwd") denied` {
		t.Fatalf("tool status line = %q, want denied command label", line)
	}
}

func TestApplyAgentEventShowsWorkingWhileAwaitingCloudToolStart(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("command", "pwd")
	m := chatModel{
		running: true,
	}

	m.applyAgentEvent(coreagent.Event{
		Type: coreagent.EventToolCallDetected,
		ToolCalls: []api.ToolCall{{
			ID: "call-1",
			Function: api.ToolCallFunction{
				Name:      "bash",
				Arguments: args,
			},
		}},
	})

	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine = %q, want Working while tool call is pending", line)
	}
}

func TestActivityLineShowsWorkingWhileAwaitingModelBeforeFirstEvent(t *testing.T) {
	m := chatModel{
		running:       true,
		awaitingModel: true,
		spinner:       0,
	}

	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine = %q, want Working while stream is open before first event", line)
	}
}

func TestActivityLineShowsWorkingAfterAssistantContentGoesIdle(t *testing.T) {
	m := chatModel{
		running: true,
		spinner: idleWorkingDelayTicks,
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "I will inspect that next."})
	// New behavior: persistent indicator always visible while running.
	if line := strings.TrimSpace(stripANSI(m.activityLine())); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine after content = %q, want Working indicator", line)
	}

	m.spinner = idleWorkingDelayTicks + 4
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine with spinner advanced = %q, want Working while stream remains open", line)
	}
}

func TestWorkingLabelKeepsLastToolWhileAwaitingModel(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("path", "README.md")
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{
		Type: coreagent.EventToolCallDetected,
		ToolCalls: []api.ToolCall{{
			ID:       "call-1",
			Function: api.ToolCallFunction{Name: "edit", Arguments: args},
		}},
	})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "edit", Args: args.ToMap()})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "edit", Content: "ok"})

	if got := m.currentWorkingPhase(); got != "edit" {
		t.Fatalf("currentWorkingPhase = %q, want last tool name while awaiting model", got)
	}
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working [edit]") {
		t.Fatalf("activityLine = %q, want Working [edit] after fast tool finished", line)
	}
}

func TestActivityLineSuppressesStallWhileToolRunning(t *testing.T) {
	args := api.NewToolCallFunctionArguments()
	args.Set("command", "sleep 900")
	m := chatModel{running: true, lastEventAt: time.Now().Add(-20 * time.Second)}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash", Args: args.ToMap()})

	line := stripANSI(m.activityLine())
	if strings.Contains(line, "no data") {
		t.Fatalf("activityLine = %q, want no stall warning while tool is running", line)
	}
	if !strings.Contains(line, "Working [bash]") {
		t.Fatalf("activityLine = %q, want Working [bash] label for the active tool", line)
	}
}

func TestActivityLineSuppressesStallWhileAwaitingModel(t *testing.T) {
	m := chatModel{
		running:       true,
		awaitingModel: true,
		lastEventAt:   time.Now().Add(-20 * time.Second),
	}

	if line := stripANSI(m.activityLine()); strings.Contains(line, "no data") {
		t.Fatalf("activityLine = %q, want no stall warning while awaiting model", line)
	}

	m.awaitingModel = false
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "no data") {
		t.Fatalf("activityLine = %q, want stall warning when stale and not awaiting", line)
	}
}

func TestApplyAgentEventKeepsDetectedBatchStableUntilComplete(t *testing.T) {
	firstArgs := api.NewToolCallFunctionArguments()
	firstArgs.Set("command", "pwd")
	secondArgs := api.NewToolCallFunctionArguments()
	secondArgs.Set("command", "ls")
	m := chatModel{
		running: true,
		spinner: idleWorkingDelayTicks,
	}

	m.applyAgentEvent(coreagent.Event{
		Type: coreagent.EventToolCallDetected,
		ToolCalls: []api.ToolCall{
			{ID: "call-1", Function: api.ToolCallFunction{Name: "bash", Arguments: firstArgs}},
			{ID: "call-2", Function: api.ToolCallFunction{Name: "bash", Arguments: secondArgs}},
		},
	})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs.ToMap()})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs.ToMap(), Content: "one"})

	if len(m.entries) != 1 {
		t.Fatalf("entries = %d, want first completed command row: %#v", len(m.entries), m.entries)
	}
	if m.entries[0].role != "tool" || m.entries[0].status != "done" {
		t.Fatalf("first command should remain stable while second is pending: %#v", m.entries[0])
	}
	if line := stripANSI(toolStatusLine(m.entries[0])); line != `Bash("pwd")` {
		t.Fatalf("completed command line = %q", line)
	}
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine = %q, want Working while second command is pending", line)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs.ToMap()})
	if len(m.entries) != 2 {
		t.Fatalf("entries after second start = %d, want finished command plus running command: %#v", len(m.entries), m.entries)
	}
	if line := stripANSI(toolStatusLine(m.entries[0])); line != `Bash("pwd")` {
		t.Fatalf("finished command line after second start = %q", line)
	}
	if line := stripANSI(toolStatusLine(m.entries[1])); line != `Bash("ls")` {
		t.Fatalf("running command line = %q", line)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs.ToMap(), Content: "two"})
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine after completed batch = %q, want Working while waiting for next model response", line)
	}
	if len(m.entries) != 2 {
		t.Fatalf("entries after batch completion = %d, want stable command rows until the next tool boundary: %#v", len(m.entries), m.entries)
	}
	for i, want := range []string{`Bash("pwd")`, `Bash("ls")`} {
		if line := stripANSI(toolStatusLine(m.entries[i])); line != want {
			t.Fatalf("completed command row %d = %q, want %q", i, line, want)
		}
	}

	thirdArgs := api.NewToolCallFunctionArguments()
	thirdArgs.Set("command", "date")
	m.applyAgentEvent(coreagent.Event{
		Type: coreagent.EventToolCallDetected,
		ToolCalls: []api.ToolCall{
			{ID: "call-3", Function: api.ToolCallFunction{Name: "bash", Arguments: thirdArgs}},
		},
	})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-3", ToolName: "bash", Args: thirdArgs.ToMap()})

	if len(m.entries) != 2 {
		t.Fatalf("entries after next tool boundary = %d, want grouped history plus running command: %#v", len(m.entries), m.entries)
	}
	if m.entries[0].role != "tool_group" || len(m.entries[0].tools) != 2 {
		t.Fatalf("completed detected batch should collapse at the next tool boundary: %#v", m.entries[0])
	}
	if line := stripANSI(toolGroupStatusLine(m.entries[0])); line != "Ran 2 commands" {
		t.Fatalf("grouped command line = %q", line)
	}
	if line := stripANSI(toolStatusLine(m.entries[1])); line != `Bash("date")` {
		t.Fatalf("running command line = %q", line)
	}
}

func TestApplyAgentEventDoesNotCollapsePartialDetectedBatch(t *testing.T) {
	firstArgs := api.NewToolCallFunctionArguments()
	firstArgs.Set("command", "pwd")
	secondArgs := api.NewToolCallFunctionArguments()
	secondArgs.Set("command", "ls")
	thirdArgs := api.NewToolCallFunctionArguments()
	thirdArgs.Set("command", "date")
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{
		Type: coreagent.EventToolCallDetected,
		ToolCalls: []api.ToolCall{
			{ID: "call-1", Function: api.ToolCallFunction{Name: "bash", Arguments: firstArgs}},
			{ID: "call-2", Function: api.ToolCallFunction{Name: "bash", Arguments: secondArgs}},
			{ID: "call-3", Function: api.ToolCallFunction{Name: "bash", Arguments: thirdArgs}},
		},
	})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs.ToMap()})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs.ToMap(), Content: "one"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs.ToMap()})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs.ToMap(), Content: "two"})

	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working") {
		t.Fatalf("activityLine before final detected call = %q, want Working while final tool is pending", line)
	}
	if len(m.entries) != 2 {
		t.Fatalf("entries before final detected call = %d, want two stable rows: %#v", len(m.entries), m.entries)
	}
	for i, want := range []string{`Bash("pwd")`, `Bash("ls")`} {
		if line := stripANSI(toolStatusLine(m.entries[i])); line != want {
			t.Fatalf("tool row %d = %q, want %q", i, line, want)
		}
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-3", ToolName: "bash", Args: thirdArgs.ToMap()})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-3", ToolName: "bash", Args: thirdArgs.ToMap(), Content: "three"})

	if len(m.entries) != 3 {
		t.Fatalf("entries after full detected batch = %#v, want stable tool rows until the next tool boundary", m.entries)
	}
	for i, want := range []string{`Bash("pwd")`, `Bash("ls")`, `Bash("date")`} {
		if line := stripANSI(toolStatusLine(m.entries[i])); line != want {
			t.Fatalf("tool row %d = %q, want %q", i, line, want)
		}
	}

	fourthArgs := api.NewToolCallFunctionArguments()
	fourthArgs.Set("command", "whoami")
	m.applyAgentEvent(coreagent.Event{
		Type: coreagent.EventToolCallDetected,
		ToolCalls: []api.ToolCall{
			{ID: "call-4", Function: api.ToolCallFunction{Name: "bash", Arguments: fourthArgs}},
		},
	})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-4", ToolName: "bash", Args: fourthArgs.ToMap()})

	if len(m.entries) != 2 || m.entries[0].role != "tool_group" || len(m.entries[0].tools) != 3 {
		t.Fatalf("entries after next detected batch starts = %#v, want one grouped history entry plus active tool", m.entries)
	}
	if line := stripANSI(toolGroupStatusLine(m.entries[0])); line != "Ran 3 commands" {
		t.Fatalf("grouped command line = %q", line)
	}
}

func TestApplyAgentEventGroupsCompletedCommandsAtNextToolBoundary(t *testing.T) {
	m := chatModel{running: true}
	firstArgs := map[string]any{"command": "pwd"}
	secondArgs := map[string]any{"command": "ls"}
	thirdArgs := map[string]any{"command": "date"}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs, Content: "one"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs, Content: "two"})

	if len(m.entries) != 2 {
		t.Fatalf("entries after second finish = %d, want two stable command rows: %#v", len(m.entries), m.entries)
	}
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-3", ToolName: "bash", Args: thirdArgs})

	if len(m.entries) != 2 {
		t.Fatalf("entries = %d, want grouped command history plus active command: %#v", len(m.entries), m.entries)
	}
	if m.entries[0].role != "tool_group" || len(m.entries[0].tools) != 2 {
		t.Fatalf("completed commands should be grouped when the next command starts: %#v", m.entries[0])
	}
	if line := stripANSI(toolGroupStatusLine(m.entries[0])); line != "Ran 2 commands" {
		t.Fatalf("grouped command line = %q", line)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-3", ToolName: "bash", Args: thirdArgs, Content: "three"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "done"})

	if len(m.entries) != 3 {
		t.Fatalf("entries after assistant content = %d, want grouped history, last command, assistant: %#v", len(m.entries), m.entries)
	}
	transcript := stripANSI(m.renderTranscript(100))
	if !strings.Contains(transcript, "• Ran 2 commands\n\n• Bash(\"date\")\n\n  done") && !strings.Contains(transcript, "done") {
		t.Fatalf("tool history should stay visually separated from assistant content:\n%s", transcript)
	}
}

func TestApplyAgentEventDoesNotGroupCompletedCommandsOnMessageDelta(t *testing.T) {
	m := chatModel{running: true}
	firstArgs := map[string]any{"command": "pwd"}
	secondArgs := map[string]any{"command": "ls"}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs, Content: "one"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs, Content: "two"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "done"})

	if len(m.entries) != 3 {
		t.Fatalf("entries = %d, want two command rows plus assistant content: %#v", len(m.entries), m.entries)
	}
	if m.entries[0].role != "tool" || m.entries[1].role != "tool" || m.entries[2].role != "assistant" {
		t.Fatalf("completed commands should not collapse on assistant content: %#v", m.entries)
	}
}

func TestApplyAgentEventGroupsPreviouslyDeniedCommandsAtNextToolBoundary(t *testing.T) {
	m := chatModel{running: true}
	firstArgs := map[string]any{"command": "pwd"}
	secondArgs := map[string]any{"command": "ls"}
	thirdArgs := map[string]any{"command": "date"}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolStatus: coreagent.ToolStatusDenied, ToolCallID: "call-1", ToolName: "bash", Args: firstArgs, Content: "Tool execution denied.", Error: "Tool execution denied."})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolStatus: coreagent.ToolStatusDenied, ToolCallID: "call-2", ToolName: "bash", Args: secondArgs, Content: "Tool execution denied.", Error: "Tool execution denied."})

	if len(m.entries) != 2 {
		t.Fatalf("entries = %d, want two stable denied command rows: %#v", len(m.entries), m.entries)
	}
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-3", ToolName: "bash", Args: thirdArgs})

	if len(m.entries) != 2 {
		t.Fatalf("entries = %d, want grouped denied command entry plus active command: %#v", len(m.entries), m.entries)
	}
	if m.entries[0].role != "tool_group" || len(m.entries[0].tools) != 2 {
		t.Fatalf("denied commands should be grouped at the next tool boundary: %#v", m.entries[0])
	}
	if line := stripANSI(toolGroupStatusLine(m.entries[0])); line != "Denied 2 commands" {
		t.Fatalf("grouped command line = %q", line)
	}
	if line := stripANSI(toolStatusLine(m.entries[1])); line != `Bash("date")` {
		t.Fatalf("running command line = %q", line)
	}
}

func TestMessagesEndWithCompactionResult(t *testing.T) {
	messages := []api.Message{{
		Role:       "tool",
		ToolName:   coreagent.CompactionToolName,
		ToolCallID: coreagent.CompactionToolCallID,
		Content:    coreagent.CompactionSummaryMessagePrefix + "summary",
	}}
	if !messagesEndWithCompactionResult(messages) {
		t.Fatal("expected compaction result")
	}
}

func TestMessageCounterLiveAndFreezesOnToolCalls(t *testing.T) {
	m := chatModel{running: true}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "hello world"})
	if got := m.entries[0].label; got != "out: ↓ 3 tokens" {
		t.Fatalf("live message label = %q, want the filling counter", got)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: " more text"})
	if got := m.entries[0].label; got != "out: ↓ 6 tokens" {
		t.Fatalf("live message label did not keep growing: %q", got)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolCallDetected, ToolCalls: []api.ToolCall{{ID: "call-1"}}})
	if got := m.entries[0].label; !strings.HasPrefix(got, "out:") || strings.Contains(got, "↓") {
		t.Fatalf("label should freeze to the final number when tool calls arrive: %q", got)
	}
}

func TestMessageCounterFreezesOnRunDone(t *testing.T) {
	m := chatModel{running: true, runStartEntryIdx: 0}
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "hello world"})

	updated, _ := m.Update(chatRunDoneMsg{}) //nolint:errcheck
	m = updated.(chatModel)
	if got := m.entries[0].label; !strings.HasPrefix(got, "out:") || strings.Contains(got, "↓") {
		t.Fatalf("run done should leave the final message counter: %q", got)
	}
}

func TestApplyAgentEventToolCallDetectedEarlyThenFinal(t *testing.T) {
	m := chatModel{running: true}

	early := coreagent.Event{Type: coreagent.EventToolCallDetected, ToolCalls: []api.ToolCall{{ID: "a", Function: api.ToolCallFunction{Name: "write"}}}}
	final := coreagent.Event{Type: coreagent.EventToolCallDetected, ToolCalls: []api.ToolCall{
		{ID: "a", Function: api.ToolCallFunction{Name: "write"}},
		{ID: "b", Function: api.ToolCallFunction{Name: "edit"}},
	}}

	m.applyAgentEvent(early)
	if phase := m.currentWorkingPhase(); phase != "write" {
		t.Fatalf("phase after early detection = %q, want write", phase)
	}

	m.applyAgentEvent(final)
	if len(m.liveMessages) == 0 || len(m.liveMessages[0].ToolCalls) != 2 {
		t.Fatalf("live tool calls after final event = %#v", m.liveMessages)
	}
}

func TestModelRequestStartedSetsWaitClock(t *testing.T) {
	m := chatModel{running: true, awaitingModel: false}
	before := time.Now()

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventModelRequestStarted})

	if !m.awaitingModel {
		t.Fatal("awaitingModel = false, want true after model_request_started")
	}
	if m.modelWaitStartedAt.IsZero() || m.modelWaitStartedAt.Before(before) {
		t.Fatalf("modelWaitStartedAt = %v, want start time >= %v", m.modelWaitStartedAt, before)
	}

	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "hi"})
	if m.awaitingModel {
		t.Fatal("awaitingModel still true after first streamed content")
	}
}

func TestActivityLineShowsWaitingPhaseDuringPrefill(t *testing.T) {
	m := chatModel{running: true, awaitingModel: false}
	args := api.NewToolCallFunctionArguments()
	args.Set("path", "/tmp/tree_spot3.png")

	// Tool finished; server round-trip for the next model call begins.
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolStarted, ToolCallID: "call-1", ToolName: "view_image", Args: args.ToMap()})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventToolFinished, ToolCallID: "call-1", ToolName: "view_image", Content: "[image]"})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventModelRequestStarted})

	// Immediately after the round starts: still just the last tool label.
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "Working [view_image]") || strings.Contains(line, "waiting") {
		t.Fatalf("activityLine = %q, want plain Working [view_image] right after round start", line)
	}

	// Minutes later (multimodal prefill): honest waiting counter appears, in seconds.
	m.modelWaitStartedAt = time.Now().Add(-95 * time.Second)
	line := stripANSI(m.activityLine())
	if !strings.Contains(line, "waiting 95s") {
		t.Fatalf("activityLine = %q, want waiting 95s during long prefill", line)
	}
	if strings.Contains(line, "no data") {
		t.Fatalf("activityLine = %q, want no stall warning while waiting phase is shown", line)
	}

	// Streaming starts: counter goes away.
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventThinkingDelta, Thinking: "hmm"})
	if line := stripANSI(m.activityLine()); strings.Contains(line, "waiting") {
		t.Fatalf("activityLine = %q, want waiting gone after first token", line)
	}
}

func TestActivityLineSuppressesNoDataWarningWhileAwaiting(t *testing.T) {
	m := chatModel{running: true, awaitingModel: true, lastEventAt: time.Now().Add(-20 * time.Second)}
	if line := stripANSI(m.activityLine()); strings.Contains(line, "no data") {
		t.Fatalf("activityLine = %q, want no stall warning while awaiting model", line)
	}
	m.awaitingModel = false
	if line := stripANSI(m.activityLine()); !strings.Contains(line, "no data") {
		t.Fatalf("activityLine = %q, want stall warning when stale and not awaiting", line)
	}
}
