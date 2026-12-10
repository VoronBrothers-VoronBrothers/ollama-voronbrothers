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
	return "Load an image from a file path and attach it so you can see its contents. Use this when the user references an image by path."
}

func (v *ViewImage) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "File path to the image (relative, absolute, or with ~).",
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

	data, note := downscaleImageIfNeeded(data)

	content := fmt.Sprintf("Image loaded: %s (%d bytes)", absPath, len(data))
	if note != "" {
		content += ". " + note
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
// multi-hour runs (incident 2026-12-10). When the longest side exceeds
// envconfig.ViewImageMaxDim() (default 1568, 0 disables), the image is scaled
// with aspect preserved and re-encoded as JPEG; anything that fails to decode
// or would not get smaller is returned unchanged. The second return value is
// a human-readable note for the tool result content.
func downscaleImageIfNeeded(data []byte) ([]byte, string) {
	maxDim := int(envconfig.ViewImageMaxDim())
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
	return out, fmt.Sprintf("downscaled from %dx%d to %dx%d (longest side capped at %dpx)", cfg.Width, cfg.Height, newW, newH, maxDim)
}
