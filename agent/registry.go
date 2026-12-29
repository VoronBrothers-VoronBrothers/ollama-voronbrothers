package agent

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/ollama/ollama/api"
)

type ToolContext struct {
	WorkingDir string
	// Model is the model driving the session, used for diagnostics (tool
	// metrics) so failures can be attributed to a specific model.
	Model string
}

type ToolResult struct {
	Content    string
	WorkingDir string
	// Images are attached to the next user message so a multimodal model can see them.
	Images []api.ImageData
	// Videos are attached to the next user message as input_video parts so a
	// video-capable model can watch them (llama.cpp mtmd, ffmpeg decode).
	Videos []api.ImageData
	// ResetContext asks the caller to drop the whole conversation and start a
	// new one with this text as the first user message. The run stops here.
	ResetContext string
	// Alarm, when set, schedules a delayed self-message for the model: after
	// Delay elapses the TUI delivers Message back to the model as a fresh user
	// message (retrying until it is idle), so a long-running model can "wake up"
	// later with its own note without blocking on sleep. Non-terminal: the run
	// continues normally after this tool.
	Alarm *ToolAlarm
	// Hibernate, when set, asks the caller to release this session's memory:
	// the TUI finishes the current transcript and quits (like ctrl+d twice),
	// freeing VRAM and RAM. A detached watcher relaunches the model later with
	// HibernateWakePrompt as its first message. Terminal: the run stops here.
	Hibernate *ToolHibernate
}

// ToolHibernate carries one scheduled self-hibernation produced by the
// hibernate tool: the model's wake note plus when the watcher should wake it.
type ToolHibernate struct {
	// ID identifies this sleep (also the file name stem in ~/.ollama/hibernate).
	ID string
	// Message is the model's own wake note: "where I stopped, what to do next".
	Message string
	// WakeAt is when the watcher should relaunch the model.
	WakeAt time.Time
	// WakePrompt is the fully parsed wake-up text (snapshot contents) the
	// relaunched session receives as its first user message. The tool builds
	// it; the session just carries it to the caller.
	WakePrompt string
}

// ToolAlarm carries one scheduled self-message produced by an alarm-style tool.
type ToolAlarm struct {
	Message string
	Delay   time.Duration
}

type Tool interface {
	Name() string
	Description() string
	Schema() api.ToolFunction
	Execute(context.Context, ToolContext, map[string]any) (ToolResult, error)
}

type ApprovalRequired interface {
	RequiresApproval(map[string]any) bool
}

// ScopedTool is implemented by tools that need per-invocation approval
// scoping beyond the tool name (e.g. shell commands scoped to the exact
// command string). Tools that don't implement this are scoped by name only.
type ScopedTool interface {
	ApprovalScope(args map[string]any) string
}

type Registry struct {
	tools map[string]Tool
}

func (r *Registry) Register(tool Tool) {
	if r == nil || tool == nil {
		return
	}
	if r.tools == nil {
		r.tools = make(map[string]Tool)
	}
	r.tools[tool.Name()] = tool
}

func (r *Registry) Get(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	tool, ok := r.tools[name]
	return tool, ok
}

func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.tools))
	for name := range r.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func (r *Registry) Tools() api.Tools {
	if r == nil {
		return nil
	}
	names := r.Names()
	apiTools := make(api.Tools, 0, len(names))
	for _, name := range names {
		tool := r.tools[name]
		apiTools = append(apiTools, api.Tool{
			Type:     "function",
			Function: tool.Schema(),
		})
	}
	return apiTools
}

func (r *Registry) Execute(ctx context.Context, toolCtx ToolContext, call api.ToolCall) (result ToolResult, err error) {
	// A tool panic (nil map, bad index, third-party code) is turned into a tool
	// error: the model sees "tool crashed" and can retry with different
	// arguments, while a multi-hour run keeps going.
	defer RecoverPanic(&err, "tool."+call.Function.Name)

	tool, ok := r.Get(call.Function.Name)
	if !ok {
		return ToolResult{}, fmt.Errorf("unknown tool: %s", call.Function.Name)
	}
	return tool.Execute(ctx, toolCtx, call.Function.Arguments.ToMap())
}

func ToolRequiresApproval(tool Tool, args map[string]any) bool {
	if tool == nil {
		return false
	}
	if t, ok := tool.(ApprovalRequired); ok {
		return t.RequiresApproval(args)
	}
	return false
}
