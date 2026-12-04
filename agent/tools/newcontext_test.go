package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/ollama/ollama/agent"
)

func TestNewContextRequiresMessage(t *testing.T) {
	tool := &NewContext{}
	if _, err := tool.Execute(context.Background(), agent.ToolContext{}, map[string]any{}); err == nil {
		t.Fatal("expected an error for a missing message")
	}
}

func TestNewContextReturnsResetMessage(t *testing.T) {
	tool := &NewContext{}
	result, err := tool.Execute(context.Background(), agent.ToolContext{}, map[string]any{"message": "  next task  "})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.ResetContext != "next task" {
		t.Fatalf("ResetContext = %q, want %q", result.ResetContext, "next task")
	}
	if !strings.Contains(result.Content, "Context cleared") {
		t.Fatalf("unexpected tool content: %q", result.Content)
	}
	if tool.Name() != "new_context" {
		t.Fatalf("unexpected tool name: %q", tool.Name())
	}
}
