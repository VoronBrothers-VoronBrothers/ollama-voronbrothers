package tools

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
	"golang.org/x/image/draw"
)

const (
	maxImageBytes = 20 * 1024 * 1024 // 20 MB raw file cap on disk
	// jpegEncodeQuality is the encoder quality for downscaled screenshots; text
	// stays legible at 85 while cutting bytes several-fold vs a PNG screenshot.
	jpegEncodeQuality = 85
)

var supportedImageExts = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true,
	".webp": true, ".gif": true, ".bmp": true,
}

// ViewImage lets a multimodal model "see" an image file by path.
type ViewImage struct{}

func (v *ViewImage) Name() string { return "view_image" }

func (v *ViewImage) Description() string {
	return "Load an image from a file path and attach it so you can see its contents. Use this when the user references an image by path. By default the attachment is downscaled to OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM (1568px) to avoid CUDA OOM on GPU-bound models; preserve=true and max_dim=0 are ignored unless explicitly allowed via OLLAMA_AGENT_VIEW_IMAGE_ALLOW_PRESERVE=1. Pass max_dim to cap the longest side. The result reports the original and presented sizes and the scale, so you can map coordinates without guessing."
}

func (v *ViewImage) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "File path to the image (relative, absolute, or with ~).",
	})
	props.Set("max_dim", api.ToolProperty{
		Type:        api.PropertyType{"number"},
		Description: "Optional: cap the longest side of the attachment (0 = original). Overrides OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM for this call only. Use a higher value (e.g. 1920) when precise coordinates matter.",
	})
	props.Set("preserve", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Optional: attach the original resolution without downscaling. Ignored unless OLLAMA_AGENT_VIEW_IMAGE_ALLOW_PRESERVE=1 (default off, to prevent OOM).",
	})
	return api.ToolFunction{
		Name:        v.Name(),
		Description: v.Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"path"},
		},
	}
}

func (v *ViewImage) RequiresApproval(map[string]any) bool { return false }

func (v *ViewImage) Execute(_ context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	path, ok := args["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return agent.ToolResult{}, fmt.Errorf("path parameter is required")
	}

	absPath, err := normalizeToolPath(toolCtx.WorkingDir, path)
	if err != nil {
		return agent.ToolResult{}, err
	}

	info, err := os.Stat(absPath)
	if err != nil {
		return agent.ToolResult{}, fmt.Errorf("cannot access file: %w", err)
	}
	if info.IsDir() {
		return agent.ToolResult{}, fmt.Errorf("path is a directory, not an image")
	}
	if info.Size() > maxImageBytes {
		return agent.ToolResult{}, fmt.Errorf("image too large (%d bytes, max %d)", info.Size(), maxImageBytes)
	}

	ext := strings.ToLower(filepath.Ext(absPath))
	if !supportedImageExts[ext] {
		// Allow anyway — some models accept any binary; just warn in content.
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return agent.ToolResult{}, fmt.Errorf("cannot read image: %w", err)
	}

	// Per-call override: preserve / max_dim win over the global env cap, but only
	// when explicitly allowed — otherwise a full-resolution 1920x1080 screenshot
	// attached verbatim OOMs a GPU-bound model (incident 2027-01-01).
	allowPreserve := os.Getenv("OLLAMA_AGENT_VIEW_IMAGE_ALLOW_PRESERVE") == "1"
	maxDim := int(envconfig.ViewImageMaxDim())
	if preserve, ok := args["preserve"].(bool); ok && preserve && allowPreserve {
		maxDim = 0
	} else if m, ok := parseIntArg(args["max_dim"]); ok {
		if m == 0 && !allowPreserve {
			// max_dim=0 would disable downscale; keep the safe cap instead.
		} else {
			maxDim = m
		}
	}

	data, note := downscaleImageIfNeeded(data, maxDim)

	content := fmt.Sprintf("Image loaded: %s (%d bytes)", absPath, len(data))
	if note != "" {
		content += ". " + note
	} else if dims := imageDims(data); dims != "" {
		content += fmt.Sprintf(" (%s, scale 1.0 — original resolution)", dims)
	}
	return agent.ToolResult{
		Content:    content,
		WorkingDir: toolCtx.WorkingDir,
		Images:     []api.ImageData{data},
	}, nil
}

// downscaleImageIfNeeded bounds the attachment size of one view_image result.
// Vision token count grows with pixel area, and a raw 4K screenshot can weigh
// tens of MB — both upload volume and llama.cpp mtmd encode time explode on
// multi-hour runs (incident 2026-12-10). When the longest side exceeds maxDim
// (0 disables), the image is scaled with aspect preserved and re-encoded as
// JPEG; anything that fails to decode or would not get smaller is returned
// unchanged. The second return value is a human-readable note for the tool
// result content, including the exact scale so coordinates can be mapped.
func downscaleImageIfNeeded(data []byte, maxDim int) ([]byte, string) {
	if maxDim <= 0 || len(data) == 0 {
		return data, ""
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return data, "" // undecodable: hand the raw bytes through as before
	}
	longest := max(cfg.Width, cfg.Height)
	if longest <= maxDim {
		return data, ""
	}

	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, ""
	}

	bounds := img.Bounds()
	scale := float64(maxDim) / float64(longest)
	newW := max(1, int(float64(bounds.Dx())*scale))
	newH := max(1, int(float64(bounds.Dy())*scale))

	resized := image.NewRGBA(image.Rect(0, 0, newW, newH))
	draw.CatmullRom.Scale(resized, resized.Bounds(), img, bounds, draw.Src, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: jpegEncodeQuality}); err != nil {
		return data, ""
	}
	out := buf.Bytes()
	if len(out) >= len(data) {
		return data, "" // re-encode grew it; keep the original
	}
	slog.Info("view_image: downscaled attachment",
		"from", fmt.Sprintf("%dx%d %s", cfg.Width, cfg.Height, format),
		"to", fmt.Sprintf("%dx%d jpeg", newW, newH),
		"bytes_before", len(data), "bytes_after", len(out))
	return out, fmt.Sprintf("downscaled from %dx%d to %dx%d (longest side capped at %dpx, scale %.4f)", cfg.Width, cfg.Height, newW, newH, maxDim, scale)
}

// imageDims returns "WxH" for a decodable image, or "" if undecodable.
func imageDims(data []byte) string {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%dx%d", cfg.Width, cfg.Height)
}
