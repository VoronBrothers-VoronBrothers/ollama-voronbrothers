package tools

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// Pointer tools give a vision model the feedback needed to click reliably:
// window focus, hover previews (tooltips/menus), typing, hotkeys, scrolling
// and dragging. All coordinates are normalized (x_norm/y_norm 0..1) and
// converted to screen pixels by the tool via xdotool getdisplaygeometry —
// the model never converts coordinates itself. These tools only make sense
// for vision/video models (they see the screen); text-only models get none.

// focusedWindowName reports the name of the currently focused window.
func focusedWindowName(ctx context.Context) string {
	out, err := exec.CommandContext(ctx, "xdotool", "getwindowfocus", "getwindowname").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}


func focusWindowByID(ctx context.Context, id string) error {
	if _, err := exec.LookPath("wmctrl"); err == nil {
		if err := exec.CommandContext(ctx, "wmctrl", "-i", "-a", id).Run(); err == nil {
			return nil
		}
	}
	if err := exec.CommandContext(ctx, "xdotool", "windowactivate", id).Run(); err != nil {
		return fmt.Errorf("windowactivate failed: %w", err)
	}
	return nil
}

// windowAtPoint finds the topmost window containing a screen pixel via
// `wmctrl -lG` (id, desktop, x, y, w, h, title). Picking the smallest
// containing rectangle approximates the topmost window well enough for
// focus-before-click.
func windowAtPoint(ctx context.Context, px, py int) (string, error) {
	if _, err := exec.LookPath("wmctrl"); err != nil {
		return "", fmt.Errorf("wmctrl not found in PATH: %w", err)
	}
	out, err := exec.CommandContext(ctx, "wmctrl", "-lG").Output()
	if err != nil {
		return "", fmt.Errorf("wmctrl -lG failed: %w", err)
	}
	bestID, bestArea := "", 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		x, y, w, h := 0, 0, 0, 0
		fmt.Sscanf(f[2], "%d", &x)
		fmt.Sscanf(f[3], "%d", &y)
		fmt.Sscanf(f[4], "%d", &w)
		fmt.Sscanf(f[5], "%d", &h)
		if w <= 0 || h <= 0 || px < x || px >= x+w || py < y || py >= y+h {
			continue
		}
		if bestID == "" || w*h < bestArea {
			bestID, bestArea = f[0], w*h
		}
	}
	if bestID == "" {
		return "", fmt.Errorf("no window contains (%d,%d)", px, py)
	}
	return bestID, nil
}

// resolveNormToPixel is the shared normalized->pixel conversion for pointer
// tools (full-screen coordinates only; crops belong to click).
func resolveNormToPixel(ctx context.Context, xNorm, yNorm float64) (int, int, error) {
	if xNorm < 0 || xNorm > 1 || yNorm < 0 || yNorm > 1 {
		return 0, 0, fmt.Errorf("x_norm/y_norm must be in 0..1, got (%v,%v)", xNorm, yNorm)
	}
	sw, sh, err := displayGeometry(ctx)
	if err != nil {
		return 0, 0, err
	}
	return normToPixel(xNorm, sw), normToPixel(yNorm, sh), nil
}

func requireXdotool() error {
	if _, err := exec.LookPath("xdotool"); err != nil {
		return fmt.Errorf("xdotool not found in PATH: %w", err)
	}
	return nil
}

// Windows lists open windows (wmctrl -l) so the model can pick a target
// window instead of guessing.
type Windows struct{}

func (w *Windows) Name() string { return "windows" }

func (w *Windows) Description() string {
	return "List open windows (id, desktop, title). Use before focusing or clicking so you pick the right window (e.g. the browser or Blender). Returns the focused window name too."
}

func (w *Windows) Schema() api.ToolFunction {
	return api.ToolFunction{
		Name:        w.Name(),
		Description: w.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object"},
	}
}

func (w *Windows) RequiresApproval(map[string]any) bool { return false }

func (w *Windows) Execute(ctx context.Context, toolCtx agent.ToolContext, _ map[string]any) (agent.ToolResult, error) {
	if _, err := exec.LookPath("wmctrl"); err != nil {
		return agent.ToolResult{}, fmt.Errorf("wmctrl not found in PATH: %w", err)
	}
	out, err := exec.CommandContext(ctx, "wmctrl", "-l").Output()
	if err != nil {
		return agent.ToolResult{}, fmt.Errorf("wmctrl -l failed: %w", err)
	}
	content := fmt.Sprintf("Focused window: %s\nWindows:\n%s", focusedWindowName(ctx), strings.TrimSpace(string(out)))
	return agent.ToolResult{Content: content, WorkingDir: toolCtx.WorkingDir}, nil
}

// FocusWindow focuses a window by id or by title substring, so clicks land
// on the right application instead of a background window.
type FocusWindow struct{}

func (f *FocusWindow) Name() string { return "focus_window" }

func (f *FocusWindow) Description() string {
	return "Focus a window by id (from `windows`) or by title substring (e.g. \"Chrome\", \"Blender\"). Use before clicking so the target app receives the click. Returns the focused window name after focusing."
}

func (f *FocusWindow) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("id", api.ToolProperty{Type: api.PropertyType{"string"}, Description: "Optional: window id from `windows` (e.g. \"0x05a0000b\")."})
	props.Set("title", api.ToolProperty{Type: api.PropertyType{"string"}, Description: "Optional: title substring (case-insensitive) — first matching window is focused."})
	return api.ToolFunction{
		Name:        f.Name(),
		Description: f.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props},
	}
}

func (f *FocusWindow) RequiresApproval(map[string]any) bool { return true }

func (f *FocusWindow) ApprovalScope(args map[string]any) string {
	return fmt.Sprintf("focus_window:id=%s,title=%s", asString(args["id"]), asString(args["title"]))
}

func (f *FocusWindow) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	id := strings.TrimSpace(asString(args["id"]))
	title := strings.TrimSpace(asString(args["title"]))
	if id == "" && title == "" {
		return agent.ToolResult{}, fmt.Errorf("focus_window requires id or title")
	}
	if id == "" {
		out, err := exec.CommandContext(ctx, "xdotool", "search", "--name", title).Output()
		if err != nil || strings.TrimSpace(string(out)) == "" {
			return agent.ToolResult{}, fmt.Errorf("no window matching title %q", title)
		}
		id = strings.TrimSpace(strings.Split(string(out), "\n")[0])
	}
	if err := focusWindowByID(ctx, id); err != nil {
		return agent.ToolResult{}, err
	}
	return agent.ToolResult{
		Content:    fmt.Sprintf("Focused window %s (now focused: %s)", id, focusedWindowName(ctx)),
		WorkingDir: toolCtx.WorkingDir,
	}, nil
}

// Hover moves the mouse without clicking and attaches a screenshot, so the
// model can see tooltips/menus before committing to a click.
type Hover struct{}

func (h *Hover) Name() string { return "hover" }

func (h *Hover) Description() string {
	return "Move the mouse (no click) to x_norm/y_norm (0..1) and attach a screenshot. Use to preview tooltips, hover menus, or confirm the target before `click`. Returns the pixel position and focused window."
}

func (h *Hover) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("x_norm", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Normalized x in 0..1."})
	props.Set("y_norm", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Normalized y in 0..1."})
	return api.ToolFunction{
		Name:        h.Name(),
		Description: h.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"x_norm", "y_norm"}},
	}
}

func (h *Hover) RequiresApproval(map[string]any) bool { return false }

func (h *Hover) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	xNorm, okX := parseFloatArg(args["x_norm"])
	yNorm, okY := parseFloatArg(args["y_norm"])
	if !okX || !okY {
		return agent.ToolResult{}, fmt.Errorf("hover requires numeric x_norm/y_norm in 0..1")
	}
	if err := requireXdotool(); err != nil {
		return agent.ToolResult{}, err
	}
	px, py, err := resolveNormToPixel(ctx, xNorm, yNorm)
	if err != nil {
		return agent.ToolResult{}, err
	}
	if err := exec.CommandContext(ctx, "xdotool", "mousemove", fmt.Sprint(px), fmt.Sprint(py)).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mousemove failed: %w", err)
	}
	if settle := int(envconfig.HoverSettleMs()); settle > 0 {
		time.Sleep(time.Duration(settle) * time.Millisecond)
	}
	result := agent.ToolResult{
		Content:    fmt.Sprintf("Hovered at screen pixel (%d,%d) (focused window: %s). Screenshot attached — check tooltips/menus before clicking.", px, py, focusedWindowName(ctx)),
		WorkingDir: toolCtx.WorkingDir,
	}
	if data, _, _, pw, ph, err := capturePNG(ctx, int(envconfig.ScreenshotMaxDim())); err == nil && len(data) > 0 {
		result.Images = []api.ImageData{data}
		result.Content += fmt.Sprintf(" Preview screenshot attached (%dx%d).", pw, ph)
	}
	return result, nil
}

// Type types text into the focused window.
type Type struct{}

func (t *Type) Name() string { return "type" }

func (t *Type) Description() string {
	return "Type text into the focused window (xdotool type). Use after focusing the right window and clicking a field. Returns the focused window name."
}

func (t *Type) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("text", api.ToolProperty{Type: api.PropertyType{"string"}, Description: "Text to type."})
	return api.ToolFunction{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"text"}},
	}
}

func (t *Type) RequiresApproval(map[string]any) bool { return true }

func (t *Type) ApprovalScope(args map[string]any) string {
	return fmt.Sprintf("type:%q", asString(args["text"]))
}

func (t *Type) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	text := asString(args["text"])
	if text == "" {
		return agent.ToolResult{}, fmt.Errorf("type requires non-empty text")
	}
	if err := requireXdotool(); err != nil {
		return agent.ToolResult{}, err
	}
	if err := exec.CommandContext(ctx, "xdotool", "type", "--delay", "10", text).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool type failed: %w", err)
	}
	return agent.ToolResult{
		Content:    fmt.Sprintf("Typed %d chars into focused window: %s", len(text), focusedWindowName(ctx)),
		WorkingDir: toolCtx.WorkingDir,
	}, nil
}

// Key sends hotkeys (xdotool key).
type Key struct{}

func (k *Key) Name() string { return "key" }

func (k *Key) Description() string {
	return "Send a key or hotkey combination (xdotool key syntax, e.g. \"ctrl+l\", \"Return\", \"Escape\", \"F5\"). Use for browser navigation, menus, and app shortcuts."
}

func (k *Key) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("keys", api.ToolProperty{Type: api.PropertyType{"string"}, Description: "Key or combination, e.g. \"ctrl+l\", \"Return\", \"Escape\"."})
	return api.ToolFunction{
		Name:        k.Name(),
		Description: k.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"keys"}},
	}
}

func (k *Key) RequiresApproval(map[string]any) bool { return true }

func (k *Key) ApprovalScope(args map[string]any) string {
	return fmt.Sprintf("key:%q", asString(args["keys"]))
}

func (k *Key) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	keys := strings.TrimSpace(asString(args["keys"]))
	if keys == "" {
		return agent.ToolResult{}, fmt.Errorf("key requires non-empty keys")
	}
	if err := requireXdotool(); err != nil {
		return agent.ToolResult{}, err
	}
	if err := exec.CommandContext(ctx, "xdotool", "key", keys).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool key failed: %w", err)
	}
	return agent.ToolResult{
		Content:    fmt.Sprintf("Sent key %q to focused window: %s", keys, focusedWindowName(ctx)),
		WorkingDir: toolCtx.WorkingDir,
	}, nil
}

// Scroll scrolls at a point.
type Scroll struct{}

func (s *Scroll) Name() string { return "scroll" }

func (s *Scroll) Description() string {
	return "Scroll at x_norm/y_norm (0..1) by clicks (positive = up, negative = down, default 3). Returns the pixel position and focused window."
}

func (s *Scroll) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("x_norm", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Normalized x in 0..1."})
	props.Set("y_norm", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Normalized y in 0..1."})
	props.Set("clicks", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional: scroll clicks (positive up, negative down, default 3)."})
	return api.ToolFunction{
		Name:        s.Name(),
		Description: s.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"x_norm", "y_norm"}},
	}
}

func (s *Scroll) RequiresApproval(map[string]any) bool { return true }

func (s *Scroll) ApprovalScope(args map[string]any) string {
	x, _ := parseFloatArg(args["x_norm"])
	y, _ := parseFloatArg(args["y_norm"])
	c, _ := parseIntArg(args["clicks"])
	return fmt.Sprintf("scroll:x=%.4f,y=%.4f,clicks=%d", x, y, c)
}

func (s *Scroll) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	xNorm, okX := parseFloatArg(args["x_norm"])
	yNorm, okY := parseFloatArg(args["y_norm"])
	if !okX || !okY {
		return agent.ToolResult{}, fmt.Errorf("scroll requires numeric x_norm/y_norm in 0..1")
	}
	clicks, _ := parseIntArg(args["clicks"])
	if clicks == 0 {
		clicks = 3
	}
	if err := requireXdotool(); err != nil {
		return agent.ToolResult{}, err
	}
	px, py, err := resolveNormToPixel(ctx, xNorm, yNorm)
	if err != nil {
		return agent.ToolResult{}, err
	}
	if err := exec.CommandContext(ctx, "xdotool", "mousemove", fmt.Sprint(px), fmt.Sprint(py)).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mousemove failed: %w", err)
	}
	// xdotool click 4 = wheel up, 5 = wheel down.
	if clicks > 0 {
		for i := 0; i < clicks; i++ {
			if err := exec.CommandContext(ctx, "xdotool", "click", "4").Run(); err != nil {
				return agent.ToolResult{}, fmt.Errorf("xdotool wheel-up failed: %w", err)
			}
		}
	} else {
		for i := 0; i < -clicks; i++ {
			if err := exec.CommandContext(ctx, "xdotool", "click", "5").Run(); err != nil {
				return agent.ToolResult{}, fmt.Errorf("xdotool wheel-down failed: %w", err)
			}
		}
	}
	return agent.ToolResult{
		Content:    fmt.Sprintf("Scrolled %d clicks at (%d,%d) (focused window: %s)", clicks, px, py, focusedWindowName(ctx)),
		WorkingDir: toolCtx.WorkingDir,
	}, nil
}

// Drag drags from one point to another (for moving objects in Blender/Photoshop).
type Drag struct{}

func (d *Drag) Name() string { return "drag" }

func (d *Drag) Description() string {
	return "Drag from (x_norm1,y_norm1) to (x_norm2,y_norm2) (all 0..1). Use to move objects, scrub timelines, or drag-and-drop. Returns both pixel positions and focused window."
}

func (d *Drag) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("x_norm1", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Start normalized x in 0..1."})
	props.Set("y_norm1", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Start normalized y in 0..1."})
	props.Set("x_norm2", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "End normalized x in 0..1."})
	props.Set("y_norm2", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "End normalized y in 0..1."})
	return api.ToolFunction{
		Name:        d.Name(),
		Description: d.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"x_norm1", "y_norm1", "x_norm2", "y_norm2"}},
	}
}

func (d *Drag) RequiresApproval(map[string]any) bool { return true }

func (d *Drag) ApprovalScope(args map[string]any) string {
	x1, _ := parseFloatArg(args["x_norm1"])
	y1, _ := parseFloatArg(args["y_norm1"])
	x2, _ := parseFloatArg(args["x_norm2"])
	y2, _ := parseFloatArg(args["y_norm2"])
	return fmt.Sprintf("drag:%.4f,%.4f->%.4f,%.4f", x1, y1, x2, y2)
}

func (d *Drag) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	x1, ok1 := parseFloatArg(args["x_norm1"])
	y1, ok2 := parseFloatArg(args["y_norm1"])
	x2, ok3 := parseFloatArg(args["x_norm2"])
	y2, ok4 := parseFloatArg(args["y_norm2"])
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return agent.ToolResult{}, fmt.Errorf("drag requires numeric x_norm1/y_norm1/x_norm2/y_norm2 in 0..1")
	}
	if err := requireXdotool(); err != nil {
		return agent.ToolResult{}, err
	}
	px1, py1, err := resolveNormToPixel(ctx, x1, y1)
	if err != nil {
		return agent.ToolResult{}, err
	}
	px2, py2, err := resolveNormToPixel(ctx, x2, y2)
	if err != nil {
		return agent.ToolResult{}, err
	}
	// mousedown -> mousemove to end -> mouseup.
	if err := exec.CommandContext(ctx, "xdotool", "mousemove", fmt.Sprint(px1), fmt.Sprint(py1)).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mousemove failed: %w", err)
	}
	if err := exec.CommandContext(ctx, "xdotool", "mousedown", "1").Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mousedown failed: %w", err)
	}
	if err := exec.CommandContext(ctx, "xdotool", "mousemove", fmt.Sprint(px2), fmt.Sprint(py2)).Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mousemove failed: %w", err)
	}
	if err := exec.CommandContext(ctx, "xdotool", "mouseup", "1").Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("xdotool mouseup failed: %w", err)
	}
	return agent.ToolResult{
		Content:    fmt.Sprintf("Dragged from (%d,%d) to (%d,%d) (focused window: %s)", px1, py1, px2, py2, focusedWindowName(ctx)),
		WorkingDir: toolCtx.WorkingDir,
	}, nil
}
