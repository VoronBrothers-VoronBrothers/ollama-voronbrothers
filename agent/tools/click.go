package tools

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// Click moves the mouse and clicks with xdotool. The model supplies only
// normalized coordinates (x_norm/y_norm in 0..1) — optionally relative to
// a `zoom` crop via origin_x/origin_y/crop_w/crop_h — and this tool
// converts them to screen pixels using the true display geometry. The
// model never converts coordinates itself, so downscaling a screenshot
// can never cause a systematic miss. After the click (unless disabled)
// a fresh screenshot is attached so the model can verify the UI changed;
// if it did not, the model re-zooms and clicks again instead of trusting
// a blind click.
type Click struct{}

func (c *Click) Name() string { return "click" }

func (c *Click) Description() string {
	return "Move the mouse and click. Give x_norm/y_norm in 0..1 relative to the full screen (from a `screenshot`), or relative to a `zoom` crop together with origin_x/origin_y/crop_w/crop_h. The tool converts normalized coordinates to screen pixels itself — do NOT convert coordinates yourself. Use `screenshot` first, `zoom` for small targets, then `click`. A fresh screenshot is attached after the click to verify the effect; if the UI did not change, re-zoom and click again."
}

func (c *Click) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("x_norm", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Normalized x in 0..1 (relative to the full screen, or to a zoom crop if origin_x is given)."})
	props.Set("y_norm", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Normalized y in 0..1 (relative to the full screen, or to a zoom crop if origin_x is given)."})
	props.Set("origin_x", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional: left edge of the zoom crop in screen pixels."})
	props.Set("origin_y", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional: top edge of the zoom crop in screen pixels."})
	props.Set("crop_w", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional: width of the zoom crop in screen pixels."})
	props.Set("crop_h", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional: height of the zoom crop in screen pixels."})
	props.Set("button", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional mouse button (1 = left, 2 = middle, 3 = right, default 1)."})
	props.Set("double", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional: 1 for a double click, 0 for a single click (default 0)."})
	return api.ToolFunction{
		Name:        c.Name(),
		Description: c.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"x_norm", "y_norm"}},
	}
}

func (c *Click) RequiresApproval(map[string]any) bool { return true }

func (c *Click) ApprovalScope(args map[string]any) string {
	// Scope to the exact action: same normalized coordinates + button only
	// after an explicit approval; different coordinates need a new approval.
	x, _ := parseFloatArg(args["x_norm"])
	y, _ := parseFloatArg(args["y_norm"])
	b, _ := parseIntArg(args["button"])
	if b == 0 {
		b = 1
	}
	return fmt.Sprintf("click:x=%.4f,y=%.4f,button=%d", x, y, b)
}

// resolveClickPixels maps normalized coordinates (full-screen or crop-relative)
// to screen pixels. This is the single place coordinate conversion happens.
func resolveClickPixels(xNorm, yNorm float64, originX, originY, cropW, cropH int, screenW, screenH int) (int, int, error) {
	if xNorm < 0 || xNorm > 1 || yNorm < 0 || yNorm > 1 {
		return 0, 0, fmt.Errorf("x_norm/y_norm must be in 0..1, got (%v,%v)", xNorm, yNorm)
	}
	if cropW > 0 || cropH > 0 {
		if cropW <= 0 || cropH <= 0 {
			return 0, 0, fmt.Errorf("crop_w/crop_h must both be positive when a crop is used")
		}
		px := originX + normToPixel(xNorm, cropW)
		py := originY + normToPixel(yNorm, cropH)
		if px < 0 || px >= screenW || py < 0 || py >= screenH {
			return 0, 0, fmt.Errorf("crop-relative pixel (%d,%d) is outside the screen %dx%d", px, py, screenW, screenH)
		}
		return px, py, nil
	}
	return normToPixel(xNorm, screenW), normToPixel(yNorm, screenH), nil
}

func (c *Click) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	xNorm, okX := parseFloatArg(args["x_norm"])
	yNorm, okY := parseFloatArg(args["y_norm"])
	if !okX || !okY {
		return agent.ToolResult{}, fmt.Errorf("click requires numeric x_norm/y_norm in 0..1")
	}
	originX, _ := parseIntArg(args["origin_x"])
	originY, _ := parseIntArg(args["origin_y"])
	cropW, _ := parseIntArg(args["crop_w"])
	cropH, _ := parseIntArg(args["crop_h"])
	button, _ := parseIntArg(args["button"])
	if button <= 0 {
		button = 1
	}
	if button < 1 || button > 3 {
		return agent.ToolResult{}, fmt.Errorf("button must be 1, 2 or 3")
	}
	double, _ := parseIntArg(args["double"])

	if _, err := exec.LookPath("xdotool"); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool not found in PATH: %w", err)
	}
	sw, sh, err := displayGeometry(ctx)
	if err != nil {
		return agent.ToolResult{}, err
	}
	px, py, err := resolveClickPixels(xNorm, yNorm, originX, originY, cropW, cropH, sw, sh)
	if err != nil {
		return agent.ToolResult{}, err
	}
	// xdotool mousemove + click, then settle, then (optionally) verify.
	if err := exec.CommandContext(ctx, "xdotool", "mousemove", fmt.Sprint(px), fmt.Sprint(py)).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mousemove failed: %w", err)
	}
	focusNote := ""
	if int(envconfig.ClickFocusFirst()) != 0 {
		// Focus the window under the point before clicking, so a click on a
		// background window (browser tab, Blender panel) does not miss.
		if id, err := windowAtPoint(ctx, px, py); err == nil {
			focusNote = fmt.Sprintf(" (focused window under point: %s)", id)
			_ = focusWindowByID(ctx, id)
		} else {
			focusNote = " (focus-first: no window found under point, clicking anyway)"
		}
	}
	if err := exec.CommandContext(ctx, "xdotool", "click", fmt.Sprint(button)).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool click failed: %w", err)
	}
	if double == 1 {
		if err := exec.CommandContext(ctx, "xdotool", "click", fmt.Sprint(button)).Run(); err != nil {
			return agent.ToolResult{}, fmt.Errorf("xdotool double-click failed: %w", err)
		}
	}
	settle := int(envconfig.ClickSettleMs())
	if settle > 0 {
		time.Sleep(time.Duration(settle) * time.Millisecond)
	}
	result := agent.ToolResult{
		Content:    fmt.Sprintf("Clicked at screen pixel (%d,%d) (button %d%s, screen %dx%d)%s. Focused window now: %s. %s", px, py, button, doubleStr(double), sw, sh, focusNote, focusedWindowName(ctx), verifyHint()),
		WorkingDir: toolCtx.WorkingDir,
	}
	if int(envconfig.ClickVerify()) != 0 {
		if data, _, _, pw, ph, err := capturePNG(ctx, int(envconfig.ScreenshotMaxDim())); err == nil && len(data) > 0 {
			result.Images = []api.ImageData{data}
			result.Content += fmt.Sprintf(" Verification screenshot attached (%dx%d): check the UI changed; if not, zoom and click again.", pw, ph)
		} else if err != nil {
			result.Content += fmt.Sprintf(" Verification screenshot failed: %v", err)
		}
	}
	return result, nil
}

func doubleStr(d int) string {
	if d == 1 {
		return ", double"
	}
	return ""
}

func verifyHint() string {
	if int(envconfig.ClickVerify()) == 0 {
		return "No verification screenshot (disabled)."
	}
	return "Verification screenshot attached — confirm the UI changed."
}
