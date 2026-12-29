package tools

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
	"golang.org/x/image/draw"
)

// Zoom crops a region of the live screen and attaches it at native
// resolution (optionally upscaled), so small UI elements stay legible.
// Use it when a full screenshot is too coarse to locate a target precisely:
// first take a `screenshot`, pick a region, then `zoom` it and localize
// inside the crop with x_norm/y_norm relative to the crop. The tool reports
// the crop origin and scale; `click` accepts crop-relative coordinates via
// `origin_x`/`origin_y`/`crop_w`/`crop_h`, and converts them to screen
// pixels itself.
type Zoom struct{}

func (z *Zoom) Name() string { return "zoom" }

func (z *Zoom) Description() string {
	return "Crop a region of the live screen and attach it enlarged, so small elements stay legible. Use when a full screenshot is too coarse to locate a target. Provide the region in screen pixels (x, y, w, h) — typically a rectangle around the target from a previous `screenshot`. Localize inside the crop with x_norm/y_norm (0..1 relative to the crop) and pass origin_x/origin_y/crop_w/crop_h to `click`."
}

func (z *Zoom) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("x", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Left edge of the crop in screen pixels (0 = left edge)."})
	props.Set("y", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Top edge of the crop in screen pixels (0 = top edge)."})
	props.Set("w", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Crop width in screen pixels."})
	props.Set("h", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Crop height in screen pixels."})
	props.Set("upscale", api.ToolProperty{Type: api.PropertyType{"number"}, Description: "Optional integer upscale factor (1..4, default 1). Use 2-3 for small text/icons."})
	return api.ToolFunction{
		Name:        z.Name(),
		Description: z.Description(),
		Parameters: api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"x", "y", "w", "h"}},
	}
}

func (z *Zoom) RequiresApproval(map[string]any) bool { return false }

func (z *Zoom) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	x, okX := parseIntArg(args["x"])
	y, okY := parseIntArg(args["y"])
	w, okW := parseIntArg(args["w"])
	h, okH := parseIntArg(args["h"])
	if !okX || !okY || !okW || !okH || w <= 0 || h <= 0 || x < 0 || y < 0 {
		return agent.ToolResult{}, fmt.Errorf("zoom requires non-negative x/y and positive w/h")
	}
	upscale := 1
	if u, ok := parseIntArg(args["upscale"]); ok && u >= 1 && u <= 4 {
		upscale = u
	}

	// Capture native (no downscale) so the crop is pixel-exact.
	data, nativeW, nativeH, _, _, err := capturePNG(ctx, 0)
	if err != nil {
		return agent.ToolResult{}, err
	}
	if x+w > nativeW || y+h > nativeH {
		return agent.ToolResult{}, fmt.Errorf("zoom region %dx%d at (%d,%d) exceeds screen %dx%d", w, h, x, y, nativeW, nativeH)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return agent.ToolResult{}, fmt.Errorf("decode screenshot: %w", err)
	}
	rect := image.Rect(x, y, x+w, y+h)
	crop := image.NewRGBA(rect)
	draw.CatmullRom.Scale(crop, crop.Bounds(), img, rect, draw.Src, nil)

	// Upscale (nearest-neighbor would be fine, but CatmullRom keeps text edges).
	presentedW, presentedH := w*upscale, h*upscale
	maxDim := int(envconfig.ZoomMaxDim())
	if maxDim > 0 && max(presentedW, presentedH) > maxDim {
		presentedW, presentedH = scaledDims(presentedW, presentedH, maxDim)
	}
	out := image.NewRGBA(image.Rect(0, 0, presentedW, presentedH))
	draw.CatmullRom.Scale(out, out.Bounds(), crop, crop.Bounds(), draw.Src, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, out); err != nil {
		return agent.ToolResult{}, fmt.Errorf("encode zoom: %w", err)
	}
	content := fmt.Sprintf("Zoom crop: origin (%d,%d), crop %dx%d, presented %dx%d (upscale %d, scale %.4f). Localize inside the crop with x_norm/y_norm (0..1 relative to the crop) and call `click` with origin_x=%d origin_y=%d crop_w=%d crop_h=%d.",
		x, y, w, h, presentedW, presentedH, upscale, float64(presentedW)/float64(w), x, y, w, h)
	return agent.ToolResult{
		Content:    content,
		WorkingDir: toolCtx.WorkingDir,
		Images:     []api.ImageData{buf.Bytes()},
	}, nil
}
