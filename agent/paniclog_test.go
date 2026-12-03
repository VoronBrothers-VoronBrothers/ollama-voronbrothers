package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ollama/ollama/api"
)

// RecoverPanic must turn a panic into an error, write a crash log, and leave
// non-panicking calls untouched. Long unattended runs rely on this.
func TestRecoverPanic(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	func() {
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("panic escaped RecoverPanic: %v", r)
			}
		}()
		err := func() (err error) {
			defer RecoverPanic(&err, "agent.test")
			panic("boom")
		}()
		if err == nil {
			t.Fatal("expected error from recovered panic")
		}
		var pe *PanicError
		if !errors.As(err, &pe) {
			t.Fatalf("expected *PanicError, got %T: %v", err, err)
		}
		if pe.Component != "agent.test" {
			t.Fatalf("component = %q", pe.Component)
		}
		if !strings.Contains(err.Error(), "boom") {
			t.Fatalf("error must mention the panic value: %v", err)
		}
		if pe.LogPath == "" {
			t.Fatal("expected a crash log path")
		}
		data, readErr := os.ReadFile(pe.LogPath)
		if readErr != nil {
			t.Fatalf("crash log missing: %v", readErr)
		}
		if !strings.Contains(string(data), "boom") || !strings.Contains(string(data), "goroutine stack") {
			t.Fatalf("crash log must hold value + stack:\n%s", data)
		}
		if dir := filepath.Dir(pe.LogPath); dir != filepath.Join(home, ".ollama", "agent", "crashes") {
			t.Fatalf("unexpected crash dir: %s", dir)
		}
	}()

	// No panic: the error passes through unchanged.
	sentinel := errors.New("sentinel")
	if err := func() (err error) {
		defer RecoverPanic(&err, "agent.test")
		return sentinel
	}(); !errors.Is(err, sentinel) {
		t.Fatalf("expected sentinel passthrough, got %v", err)
	}
}

// prunePanicLogs must bound the number of crash files.
func TestPrunePanicLogs(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < keepPanicLogs+5; i++ {
		name := filepath.Join(dir, "crash-20260101-0000"+string(rune('a'+i))+".log")
		if err := os.WriteFile(name, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	prunePanicLogs(dir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != keepPanicLogs {
		t.Fatalf("kept %d logs, want %d", len(entries), keepPanicLogs)
	}
}

// panicTool panics on Execute to prove a crashing tool cannot kill a run.
type panicTool struct{}

func (panicTool) Name() string        { return "panictool" }
func (panicTool) Description() string { return "panics" }
func (panicTool) Schema() api.ToolFunction {
	return api.ToolFunction{Name: "panictool"}
}
func (panicTool) Execute(context.Context, ToolContext, map[string]any) (ToolResult, error) {
	panic("tool exploded")
}

func TestRegistryExecuteRecoversToolPanic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	reg := &Registry{}
	reg.Register(panicTool{})

	res, err := reg.Execute(context.Background(), ToolContext{}, api.ToolCall{
		Function: api.ToolCallFunction{Name: "panictool"},
	})
	if err == nil {
		t.Fatalf("expected an error, got result %+v", res)
	}
	if !strings.Contains(err.Error(), "tool exploded") {
		t.Fatalf("error must carry the panic value: %v", err)
	}
}

// A panic deep inside a run must surface as an error and keep the dialog, so an
// unattended multi-hour session does not lose what the model already produced.
func TestSessionRunRecoversPanicAndKeepsMessages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	args := api.NewToolCallFunctionArguments()
	client := &fakeClient{responses: [][]api.ChatResponse{
		{{Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
			ID:       "call-1",
			Function: api.ToolCallFunction{Name: "panictool", Arguments: args},
		}}}}},
	}}
	registry := &Registry{}
	registry.Register(panicTool{})

	session := &Session{
		Client:        client,
		Tools:         registry,
		ApprovalState: approvalStateForTest(true, nil),
	}
	result, err := session.Run(context.Background(), RunOptions{
		ChatID:      "chat-1",
		Model:       "model",
		NewMessages: []api.Message{{Role: "user", Content: "use the broken tool"}},
	})
	// The tool-level recover turns the panic into a normal tool error, so the
	// run continues: the model sees "tool exploded" and can retry instead of
	// the whole session dying.
	if result == nil {
		t.Fatal("expected a result")
	}
	if len(result.Messages) < 3 {
		t.Fatalf("expected user+assistant+tool messages, got %d (%v)", len(result.Messages), err)
	}
	if result.Messages[0].Role != "user" {
		t.Fatalf("first message must be the user prompt, got %q", result.Messages[0].Role)
	}
	var toolMsg string
	for _, m := range result.Messages {
		if m.Role == "tool" {
			toolMsg = m.Content
		}
	}
	if !strings.Contains(toolMsg, "tool exploded") {
		t.Fatalf("tool message must report the crash, got %q (err=%v)", toolMsg, err)
	}
}
