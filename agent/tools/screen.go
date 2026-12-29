package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// Shared screen-capture helpers for screenshot / zoom / click. Everything is
// derived from the live X11 display (:0.0) via ffmpeg x11grab, so the
// coordinates the model sees always correspond to real screen pixels.
// Coordinate conversion is done here, never by the model: the model only
// ever supplies normalized x_norm/y_norm in 0..1 (or explicit pixels), and
// the tool maps them to screen pixels with the true display geometry.

func displayGeometry(ctx context.Context) (w, h int, err error) {
	out, err := exec.CommandContext(ctx, "xdotool", "getdisplaygeometry").Output()
	if err != nil {
		return 0, 0, fmt.Errorf("xdotool getdisplaygeometry failed: %w", err)
	}
	var gw, gh int
	if _, err := fmt.Sscanf(string(out), "%d %d", &gw, &gh); err != nil || gw <= 0 || gh <= 0 {
		return 0, 0, fmt.Errorf("cannot parse display geometry %q", string(out))
	}
	return gw, gh, nil
}

// capturePNG takes a single PNG frame of the screen with ffmpeg x11grab.
// If maxDim > 0 and the longest side exceeds it, the frame is downscaled
// (preserving aspect) via ffmpeg's scale filter; the returned scale is
// presentedW/nativeW, so callers can report it exactly.
func capturePNG(ctx context.Context, maxDim int) (data []byte, nativeW, nativeH, presentedW, presentedH int, err error) {
	nw, nh, err := displayGeometry(ctx)
	if err != nil {
		return nil, 0, 0, 0, 0, err
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	out := filepath.Join(dir, "ollama", "screenshots", fmt.Sprintf("screen-%d.png", time.Now().UnixNano()))
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return nil, 0, 0, 0, 0, err
	}
	args := []string{
		"-y", "-f", "x11grab", "-framerate", "1", "-t", "1",
		"-i", ":0.0", "-frames:v", "1", "-c:v", "png",
	}
	if maxDim > 0 && max(nw, nh) > maxDim {
		// scale=Wx-2 keeps the longest side at maxDim and the other side even.
		args = append(args, "-vf", fmt.Sprintf("scale=%d:-2", maxDim))
		presentedW, presentedH = scaledDims(nw, nh, maxDim)
	} else {
		presentedW, presentedH = nw, nh
	}
	args = append(args, out)
	if err := exec.CommandContext(ctx, "ffmpeg", args...).Run(); err != nil {
		return nil, 0, 0, 0, 0, fmt.Errorf("ffmpeg screen capture failed: %w", err)
	}
	data, err = os.ReadFile(out)
	if err != nil {
		return nil, 0, 0, 0, 0, fmt.Errorf("cannot read screenshot: %w", err)
	}
	if len(data) == 0 {
		return nil, 0, 0, 0, 0, fmt.Errorf("screenshot is empty")
	}
	return data, nw, nh, presentedW, presentedH, nil
}

func scaledDims(w, h, maxDim int) (int, int) {
	if max(w, h) <= maxDim {
		return w, h
	}
	if w >= h {
		return maxDim, max(2, (h*maxDim)/w)
	}
	return max(2, (w*maxDim)/h), maxDim
}

// normToPixel converts a normalized coordinate (0..1) to a screen pixel.
// The model never does this arithmetic; the tool does it with the true
// display size, so a downscaled screenshot can never cause a systematic miss.
func normToPixel(norm float64, size int) int {
	if norm <= 0 {
		return 0
	}
	if norm >= 1 {
		return size - 1
	}
	return int(norm*float64(size) + 0.5)
}

// parseFloatArg accepts float64 / int / string numbers from tool arguments.
func parseFloatArg(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case string:
		if n == "" {
			return 0, false
		}
		var f float64
		if _, err := fmt.Sscanf(n, "%g", &f); err != nil {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func parseIntArg(v any) (int, bool) {
	f, ok := parseFloatArg(v)
	if !ok {
		return 0, false
	}
	return int(f), true
}
