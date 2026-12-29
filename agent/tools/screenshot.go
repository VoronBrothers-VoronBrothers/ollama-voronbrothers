package tools

import (
	"context"
	"fmt"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// Screenshot captures the live X11 screen as a PNG and attaches it. It is
// the grounding image for `click`: the model localizes an element on this
// screenshot with normalized coordinates (x_norm/y_norm 0..1) and `click`
// converts them to screen pixels itself. The attachment is capped by
// OLLAMA_AGENT_SCREENSHOT_MAX_DIM (default 1920 = native); because clicks
// use normalized coordinates, downscaling the view never breaks clicks.
type Screenshot struct{}

func (s *Screenshot) Name() string { return "screenshot" }

func (s *Screenshot) Description() string {
	return "Capture the current screen as a PNG and attach it so you can see it. Use this before clicking: localize the target element with normalized coordinates x_norm/y_norm (0..1, relative to the full screen) and pass them to `click`. Do NOT convert coordinates to pixels yourself — `click` does that with the true screen size."
}

func (s *Screenshot) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        s.Name(),
		Description: s.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object"},
	}
}

func (s *Screenshot) RequiresApproval(map[string]any) bool { return false }

func (s *Screenshot) Execute(ctx context.Context, toolCtx agent.ToolContext, _ map[string]any) (agent.ToolResult, error) {
	maxDim := int(envconfig.ScreenshotMaxDim())
	data, nativeW, nativeH, presentedW, presentedH, err := capturePNG(ctx, maxDim)
	if err != nil {
		return agent.ToolResult{}, err
	}
	content := fmt.Sprintf("Screenshot captured: native %dx%d, presented %dx%d (scale %.4f). Localize the target with x_norm/y_norm in 0..1 (relative to the full screen) and call `click`; the tool converts to pixels.",
		nativeW, nativeH, presentedW, presentedH, float64(presentedW)/float64(nativeW))
	return agent.ToolResult{
		Content:    content,
		WorkingDir: toolCtx.WorkingDir,
		Images:     []api.ImageData{data},
	}, nil
}
