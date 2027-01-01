package tools

import (
	"context"
	"errors"
	"strings"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

// NewContext lets the model drop its own conversation context and continue in
// the same TUI session with a fresh prompt. The tool itself never talks to a
// model: it returns a reset request, the agent session ends the run, and the
// caller (TUI) clears the chat and starts a new run with the message.
//
// By default (hardcoded) it also relaunches on a rebuilt binary: if
// voron-build.sh replaced the binary while the session was running, the
// TUI quits and re-execs the new binary in the same PID/terminal, so the
// fresh context runs on the new build instead of the stale in-process one.
// When no new binary is present, the reset falls back to an in-process
// reload of skills, MCP tools, env vars and the system prompt.
//
// Use case: each new task starts with an empty context, so a long-lived
// session does not carry the previous task's history (and token cost).
type NewContext struct{}

func (t *NewContext) Name() string { return "new_context" }

func (t *NewContext) Description() string {
	return "Clear the whole conversation context and continue in the same session with the given message as the only content. The reset also reloads skills, MCP tools, env vars and the system prompt. If the binary was rebuilt while the session was running (voron-build), the TUI relaunches on the new binary in the same terminal. Use it when the current task is finished and the next task must start from a clean context."
}

func (t *NewContext) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("message", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Message for yourself: it becomes the first (and only) user message of the new, empty context.",
	})
	return api.ToolFunction{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"message"}},
	}
}

func (t *NewContext) Execute(_ context.Context, _ agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	message, _ := args["message"].(string)
	message = strings.TrimSpace(message)
	if message == "" {
		return agent.ToolResult{}, errors.New("message parameter is required")
	}
	return agent.ToolResult{
		Content:      "Context cleared. This run stops here; the message was delivered as the first user message of the new empty context. If a rebuilt binary was detected on disk, the TUI relaunches on the new binary.",
		ResetContext: message,
	}, nil
}
