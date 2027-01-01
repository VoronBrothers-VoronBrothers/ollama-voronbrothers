package tools

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/envconfig"
)

// makeTestPNG writes a noisy PNG of the given size (noise compresses poorly,
// like real screenshots, so downscale+JPEG-recompress actually shrinks it) and
// returns its path.
func makeTestPNG(t *testing.T, w, h int) string {
	t.Helper()
	rng := rand.New(rand.NewSource(42))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: uint8(rng.Intn(256)), G: uint8(rng.Intn(256)), B: uint8(rng.Intn(256)), A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "test.png")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// A large image must be downscaled so its longest side <= max dim (env
// OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM, default 1568). This keeps the attachment
// small and bounded for llama.cpp mtmd encode time.
func TestViewImageDownscalesLargePNG(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "64")
	envconfig.ResetCacheForTest()
	defer envconfig.ResetCacheForTest()

	path := makeTestPNG(t, 200, 100) // longest side = 200 > 64
	v := &ViewImage{}
	result, err := v.Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(result.Images))
	}

	// Decode the result and verify dimensions.
	img, _, err := image.Decode(bytes.NewReader(result.Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	bounds := img.Bounds()
	longest := bounds.Dx()
	if bounds.Dy() > longest {
		longest = bounds.Dy()
	}
	if longest > 64 {
		t.Fatalf("longest side = %d, want <= 64", longest)
	}

	// Content should mention downscale.
	if !contains(result.Content, "downscaled") {
		t.Fatalf("content missing downscale note: %q", result.Content)
	}
}

// An image already smaller than the max dim passes through unchanged.
func TestViewImageKeepsSmallPNG(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "1568")
	envconfig.ResetCacheForTest()
	defer envconfig.ResetCacheForTest()

	path := makeTestPNG(t, 32, 32) // smaller than cap
	v := &ViewImage{}
	result, err := v.Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(result.Images))
	}

	img, _, err := image.Decode(bytes.NewReader(result.Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	bounds := img.Bounds()
	if bounds.Dx() != 32 || bounds.Dy() != 32 {
		t.Fatalf("dimensions = %dx%d, want 32x32 (unchanged)", bounds.Dx(), bounds.Dy())
	}
	if contains(result.Content, "downscaled") {
		t.Fatalf("small image should not be downscaled: %q", result.Content)
	}
}

// 0 disables downscaling entirely.
func TestViewImageMaxDimZeroDisablesDownscale(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "0")
	envconfig.ResetCacheForTest()
	defer envconfig.ResetCacheForTest()

	path := makeTestPNG(t, 1200, 600) // large but under the 20MB file cap; downscale disabled
	v := &ViewImage{}
	result, err := v.Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Images) != 1 {
		t.Fatalf("images = %d, want 1", len(result.Images))
	}

	img, _, err := image.Decode(bytes.NewReader(result.Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	bounds := img.Bounds()
	longest := bounds.Dx()
	if bounds.Dy() > longest {
		longest = bounds.Dy()
	}
	if longest < 600 {
		t.Fatalf("longest side = %d, want >= 600 (no downscale with cap=0)", longest)
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && search(s, sub)
}

func search(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// Per-call preserve=true must keep the original resolution only when
// OLLAMA_AGENT_VIEW_IMAGE_ALLOW_PRESERVE=1; by default it is ignored
// (downscale stays on, preventing CUDA OOM).
func TestViewImagePreserveKeepsOriginal(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "64")
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_ALLOW_PRESERVE", "1")
	envconfig.ResetCacheForTest()
	defer envconfig.ResetCacheForTest()

	path := makeTestPNG(t, 200, 100)
	v := &ViewImage{}
	result, err := v.Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{"path": path, "preserve": true})
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(result.Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 200 || img.Bounds().Dy() != 100 {
		t.Fatalf("preserve changed dims: %dx%d want 200x100", img.Bounds().Dx(), img.Bounds().Dy())
	}
	if !contains(result.Content, "scale 1.0") {
		t.Fatalf("preserve content missing scale note: %q", result.Content)
	}
}

func TestViewImagePreserveIgnoredByDefault(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "64")
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_ALLOW_PRESERVE", "")
	envconfig.ResetCacheForTest()
	defer envconfig.ResetCacheForTest()
	path := makeTestPNG(t, 200, 100)
	v := &ViewImage{}
	result, err := v.Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{"path": path, "preserve": true})
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(result.Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() > 64 || img.Bounds().Dy() > 64 {
		t.Fatalf("preserve was not ignored by default: %dx%d", img.Bounds().Dx(), img.Bounds().Dy())
	}
}

// Per-call max_dim overrides the global cap.
func TestViewImageMaxDimOverride(t *testing.T) {
	t.Setenv("OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM", "64")
	envconfig.ResetCacheForTest()
	defer envconfig.ResetCacheForTest()

	path := makeTestPNG(t, 200, 100)
	v := &ViewImage{}
	result, err := v.Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{"path": path, "max_dim": float64(200)})
	if err != nil {
		t.Fatal(err)
	}
	img, _, err := image.Decode(bytes.NewReader(result.Images[0]))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds().Dx() != 200 {
		t.Fatalf("max_dim=200 changed dims: %dx%d want 200x100", img.Bounds().Dx(), img.Bounds().Dy())
	}
}
