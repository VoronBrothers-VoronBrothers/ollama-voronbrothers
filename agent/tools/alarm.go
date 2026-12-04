package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

// Alarm lets the model schedule a delayed self-message ("alarm clock"). The tool
// itself never blocks: it records the message + delay, the run continues and ends
// normally (the model can finish work / emit its stop token), and later — after the
// chosen interval — the TUI delivers the message back to the model as a fresh user
// message. If the model is busy at that moment the delivery is safely deferred
// until it goes idle, so a long-running task is never interrupted mid-step.
type Alarm struct{}

func (t *Alarm) Name() string { return "alarm" }

func (t *Alarm) Description() string {
	return "Schedule your own message to be delivered back to you after a delay. Use it when you must wait for something external (a build, a download, a background job, an awaited result): write the note in `message`, pick how long to wait in `delay_minutes`, finish working and stop — then the message comes to you again so you can continue."
}

func (t *Alarm) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("message", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "The message that will be delivered back to YOU later and lets you resume work. Write it as a self-note: what state to check, what to do next.",
	})
	props.Set("delay_minutes", api.ToolProperty{
		Type:        api.PropertyType{"number"},
		Description: "How many minutes from now to deliver the message back to you (positive number; e.g. 25).",
	})
	return api.ToolFunction{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters:  api.ToolFunctionParameters{Type: "object", Properties: props, Required: []string{"message", "delay_minutes"}},
	}
}

func (t *Alarm) Execute(_ context.Context, _ agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	message := strings.TrimSpace(asString(args["message"]))
	if message == "" {
		return agent.ToolResult{}, errors.New("message parameter is required")
	}
	delayMin := asFloat(args["delay_minutes"])
	if delayMin <= 0 || math.IsNaN(delayMin) || math.IsInf(delayMin, 0) {
		return agent.ToolResult{}, errors.New("delay_minutes must be a positive number (e.g. 25)")
	}
	delay := time.Duration(math.Round(delayMin * float64(time.Minute)))

	now := time.Now()
	arrival := now.Add(delay)
	content := fmt.Sprintf(
		"Alarm set at %s (local current time). Your message will be delivered back to you around %s (~%s from now). This is only a setup acknowledgement, NOT your scheduled message arriving — finish the rest of this turn and stop; the real message comes later.",
		now.Format("2006-01-02 15:04:05"),
		arrival.Format("2006-01-02 15:04:05"),
		humanDuration(delay),
	)
	return agent.ToolResult{
		Content: content,
		Alarm:   &agent.ToolAlarm{Message: message, Delay: delay},
	}, nil
}

func asString(v any) string { s, _ := v.(string); return s }

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case int:
		return float64(n)
	default:
		var f float64
		if s, ok := v.(string); ok && s != "" {
			fmt.Sscanf(s, "%g", &f)
		}
		return f
	}
}

func humanDuration(d time.Duration) string {
	switch {
	case d.Hours() >= 2:
		return fmt.Sprintf("%.1fh", d.Hours())
	case d >= time.Minute:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	default:
		return fmt.Sprintf("%.0f s", d.Seconds())
	}
}
