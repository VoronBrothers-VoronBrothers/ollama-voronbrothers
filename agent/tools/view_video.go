package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// ViewVideo lets a video-capable model watch a short clip of the screen.
// It records with ffmpeg x11grab for OLLAMA_AGENT_VIDEO_DURATION_SEC seconds
// at OLLAMA_AGENT_VIDEO_FPS fps (llama.cpp mtmd resamples to --video-fps on
// the server side), then attaches the mp4 as an input_video part. Only the
// latest video stays in context (session pruning drops older ones).
type ViewVideo struct{}

func (v *ViewVideo) Name() string { return "view_video" }

func (v *ViewVideo) Description() string {
	return "Record a short screen clip (default 2s at 5 fps) and watch it as a video. Use when the user asks to see what is happening on the screen or to watch a video file."
}

func (v *ViewVideo) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Optional: path to an existing video file (mp4/webm/avi) to watch instead of recording the screen.",
	})
	props.Set("duration_sec", api.ToolProperty{
		Type:        api.PropertyType{"number"},
		Description: "Recording duration in seconds (default from OLLAMA_AGENT_VIDEO_DURATION_SEC, 2).",
	})
	return api.ToolFunction{
		Name:        v.Name(),
		Description: v.Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
		},
	}
}

func (v *ViewVideo) RequiresApproval(map[string]any) bool { return false }

func (v *ViewVideo) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	duration := int(envconfig.VideoDurationSec())
	if d, ok := args["duration_sec"].(float64); ok && d > 0 {
		duration = int(d)
	}
	if duration <= 0 {
		duration = 2
	}
	fps := int(envconfig.VideoFPS())
	if fps <= 0 {
		fps = 5
	}

	if path, ok := args["path"].(string); ok && strings.TrimSpace(path) != "" {
		absPath, err := normalizeToolPath(toolCtx.WorkingDir, path)
		if err != nil {
			return agent.ToolResult{}, err
		}
		info, err := os.Stat(absPath)
		if err != nil {
			return agent.ToolResult{}, fmt.Errorf("cannot access video file: %w", err)
		}
		if info.IsDir() {
			return agent.ToolResult{}, fmt.Errorf("path is a directory, not a video")
		}
		if info.Size() > maxImageBytes {
			return agent.ToolResult{}, fmt.Errorf("video too large (%d bytes, max %d)", info.Size(), maxImageBytes)
		}
		data, err := os.ReadFile(absPath)
		if err != nil {
			return agent.ToolResult{}, fmt.Errorf("cannot read video: %w", err)
		}
		return agent.ToolResult{
			Content:    fmt.Sprintf("Video loaded: %s (%d bytes)", absPath, len(data)),
			WorkingDir: toolCtx.WorkingDir,
			Videos:     []api.ImageData{data},
		}, nil
	}

	// Record the screen via ffmpeg x11grab (X11 / KDE Plasma).
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return agent.ToolResult{}, fmt.Errorf("ffmpeg not found in PATH: %w", err)
	}
	dir, err := os.UserCacheDir()
	if err != nil {
		dir = os.TempDir()
	}
	out := filepath.Join(dir, "ollama", "video", fmt.Sprintf("screen-%d.mp4", time.Now().Unix()))
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return agent.ToolResult{}, err
	}
	cmd := exec.CommandContext(ctx, "ffmpeg", "-y",
		"-f", "x11grab", "-framerate", strconv.Itoa(fps),
		"-t", strconv.Itoa(duration),
		"-i", ":0.0",
		"-c:v", "libx264", "-pix_fmt", "yuv420p",
		"-vf", "scale=1280:-2",
		out)
	if err := cmd.Run(); err != nil {
		return agent.ToolResult{}, fmt.Errorf("ffmpeg screen recording failed: %w", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		return agent.ToolResult{}, fmt.Errorf("cannot read recorded video: %w", err)
	}
	if len(data) == 0 {
		return agent.ToolResult{}, fmt.Errorf("recorded video is empty")
	}
	return agent.ToolResult{
		Content:    fmt.Sprintf("Screen clip recorded: %s (%d bytes, %ds @ %dfps)", out, len(data), duration, fps),
		WorkingDir: toolCtx.WorkingDir,
		Videos:     []api.ImageData{data},
	}, nil
}
