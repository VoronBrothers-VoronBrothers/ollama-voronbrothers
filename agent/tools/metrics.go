package tools

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/envconfig"
)

// Machine-readable error codes for tool diagnostics. The exact wording of an
// error message is for the model; the code is for us — it makes failure
// statistics stable while messages keep improving.
const (
	editCodePathRequired   = "path_required"
	editCodeMissingOldText = "missing_old_text"
	editCodeBadShape       = "bad_shape"
	editCodeNotFound       = "not_found"
	editCodeAmbiguous      = "ambiguous"
	editCodeOverlap        = "overlap"
	editCodeNoChange       = "no_change"
	editCodeTooLarge       = "too_large"
	editCodeConflict       = "conflict"
	editCodeIO             = "io"
	editCodeCanceled       = "canceled"
	editCodeUnknown        = "unknown"
)

// codedError attaches a stable diagnostic code to a tool error while keeping
// the human/model-facing message intact.
type codedError struct {
	code string
	err  error
}

func (e *codedError) Error() string { return e.err.Error() }
func (e *codedError) Unwrap() error { return e.err }
func (e *codedError) Code() string  { return e.code }

// withCode tags err with a diagnostic code; nil stays nil.
func withCode(code string, err error) error {
	if err == nil {
		return nil
	}
	return &codedError{code: code, err: err}
}

// errorCode extracts the diagnostic code from a tool error, falling back to
// "unknown" so the statistics always have a bucket.
func errorCode(err error) string {
	var coded *codedError
	if errors.As(err, &coded) {
		return coded.code
	}
	return editCodeUnknown
}

// toolMetric is one JSONL record appended to the tool metrics log.
type toolMetric struct {
	TS         string `json:"ts"`
	Tool       string `json:"tool"`
	Model      string `json:"model,omitempty"`
	Path       string `json:"path,omitempty"`
	Outcome    string `json:"outcome"` // ok | partial | dry_run | error
	Code       string `json:"code,omitempty"`
	Edits      int    `json:"edits,omitempty"`
	Applied    int    `json:"applied,omitempty"`
	Failed     int    `json:"failed,omitempty"`
	Inserts    int    `json:"inserts,omitempty"`
	Whitespace bool   `json:"whitespace,omitempty"`
	MS         int64  `json:"ms,omitempty"`
}

var (
	metricsMu   sync.Mutex
	metricsOnce bool
	metricsOff  bool
	metricsPath string
)

// touchMetrics resolves once where tool metrics go: an explicit
// OLLAMA_TOOL_METRICS_FILE wins, OLLAMA_TOOL_METRICS=0 disables, and test
// binaries never write (so `go test` cannot pollute real statistics).
func touchMetrics() {
	if metricsOnce {
		return
	}
	metricsOnce = true
	switch strings.ToLower(strings.TrimSpace(envconfig.Var("OLLAMA_TOOL_METRICS"))) {
	case "0", "off", "false", "no":
		metricsOff = true
		return
	}
	if path := strings.TrimSpace(envconfig.Var("OLLAMA_TOOL_METRICS_FILE")); path != "" {
		metricsPath = path
		return
	}
	if strings.HasSuffix(os.Args[0], ".test") {
		metricsOff = true
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		metricsOff = true
		return
	}
	metricsPath = filepath.Join(home, ".ollama", "metrics", "tools.jsonl")
}

// recordToolMetric appends one record to the metrics log. Diagnostics must
// never break a tool call: every failure here is swallowed.
func recordToolMetric(rec toolMetric) {
	touchMetrics()
	if metricsOff || metricsPath == "" {
		return
	}
	if rec.TS == "" {
		rec.TS = time.Now().Format(time.RFC3339)
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return
	}
	metricsMu.Lock()
	defer metricsMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(metricsPath), 0o755); err != nil {
		metricsOff = true
		return
	}
	f, err := os.OpenFile(metricsPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		metricsOff = true
		return
	}
	defer f.Close()
	_, _ = f.Write(append(line, '\n'))
}

// editRunStats collects what happened during one edit call (counters only).
type editRunStats struct {
	edits      int
	applied    int
	failed     int
	inserts    int
	whitespace bool
	// code is the dominant failure code for a partial run (on_error="apply").
	code string
}

// recordEditMetric writes the metric record for one finished edit call.
func recordEditMetric(toolCtx agent.ToolContext, path string, stats editRunStats, dryRun bool, err error) {
	rec := toolMetric{
		Tool:       "edit",
		Model:      toolCtx.Model,
		Path:       path,
		Edits:      stats.edits,
		Applied:    stats.applied,
		Failed:     stats.failed,
		Inserts:    stats.inserts,
		Whitespace: stats.whitespace,
	}
	switch {
	case err != nil:
		rec.Outcome = "error"
		rec.Code = errorCode(err)
	case stats.failed > 0:
		rec.Outcome = "partial"
		rec.Code = stats.code
	case dryRun:
		rec.Outcome = "dry_run"
	default:
		rec.Outcome = "ok"
	}
	recordToolMetric(rec)
}

// primaryCode picks the code that best summarizes a batch of edit failures:
// the most frequent one, so mixed batches still land in the dominant bucket.
func primaryCode(codes []string) string {
	if len(codes) == 0 {
		return editCodeUnknown
	}
	counts := make(map[string]int, len(codes))
	best, bestCount := codes[0], 0
	for _, code := range codes {
		counts[code]++
		if counts[code] > bestCount {
			best, bestCount = code, counts[code]
		}
	}
	return best
}
