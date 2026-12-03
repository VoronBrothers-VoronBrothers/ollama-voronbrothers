package agent

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Spillover: when a tool result exceeds the threshold, write full content to
// a file and replace in-context content with a pointer. The model can then
// decide whether to read the file (partially or fully) via its file tools.
//
// Why: long bash outputs, large file reads, web extracts eat tokens. Spillover
// keeps only a preview + path in context; full text lives on disk.
//
// File location: os.TempDir()/ollama-spill/{hash}.txt  (e.g. /tmp/ollama-spill/)
// Cleanup: TTL 24h via cleanupSpillFiles; OS also cleans /tmp periodically.

const (
	// spillThresholdRunes is the rune count above which spillover activates.
	// ~15000 runes ≈ 4000 tokens — enough to be painful, small enough to preview.
	spillThresholdRunes = 15000

	// spillPreviewRunes is how many runes of head content remain in context.
	// Model sees the start of the output and can decide if it needs more.
	spillPreviewRunes = 2000

	// spillTailRunes is how many runes from the END stay in context. Tail matters:
	// logs typically end with errors/summaries, so head-only previews hide them.
	spillTailRunes = 1000

	// spillTTL is how long spill files are kept on disk. Long enough that a
	// resumed multi-hour session still finds the file its context points to.
	spillTTL = 72 * time.Hour
)

// spillDir returns the directory for spilled tool output files.
// Uses os.TempDir() (/tmp on Linux, %TEMP% on Windows) so that large
// transient outputs don't accumulate in the user's home directory.
// The OS (systemd-tmpfiles) periodically cleans /tmp; our own cleanupSpillFiles
// adds a 24h TTL as an extra safeguard for long-lived sessions.
func spillDir() string {
	// OLLAMA_SPILL_DIR overrides the location (used by tests so parallel
	// fuzz workers never share one directory).
	if custom := os.Getenv("OLLAMA_SPILL_DIR"); custom != "" {
		os.MkdirAll(custom, 0o755)
		return custom
	}
	tmp := os.TempDir()
	if tmp == "" {
		return ""
	}
	dir := filepath.Join(tmp, "ollama-spill")
	os.MkdirAll(dir, 0o755)
	return dir
}

// spillToolResult checks if content exceeds the spillover threshold. If so:
//   - writes full content to ~/.ollama/cache/spill/{hash}.txt
//   - returns a replacement string with preview + pointer
//
// If content is under threshold, returns it unchanged (no file written).
func spillToolResult(toolName, content string) string {
	if len([]rune(content)) <= spillThresholdRunes {
		return content
	}
	replacement, _ := spillToFile(toolName, content)
	return replacement
}

// spillToFile writes content to the spill directory and returns the preview
// text plus the file path. When the write fails (or the temp dir is
// unavailable) it returns the original content and an empty path.
func spillToFile(toolName, content string) (string, string) {
	return spillToDir(spillDir(), toolName, content)
}

// spillToDir is spillToFile with an explicit directory. Used by tests so
// parallel workers never share one directory, and by callers that need a
// deterministic location.
func spillToDir(dir, toolName, content string) (string, string) {
	if dir == "" {
		// Can't determine temp dir — fall back to normal truncation (no spill).
		return content, ""
	}

	// Lazily drop stale spill files. Previously this was declared but never
	// called, so /tmp/ollama-spill grew without bound during long runs.
	cleanupSpillFiles()

	hash := sha256.Sum256([]byte(toolName + "\x00" + content))
	filename := fmt.Sprintf("%x.txt", hash[:8])
	filePath := filepath.Join(dir, filename)

	runesSlice := []rune(content)
	runes := len(runesSlice)
	if runes == 0 {
		return content, ""
	}

	if err := os.WriteFile(filePath, []byte(content), 0o644); err != nil {
		// Write failed — keep original content (will be truncated normally).
		return content, ""
	}

	// Head and tail must never exceed the content: this function is also called
	// from spillPathFor on short outputs (budget already exhausted), not only on
	// oversized ones. Clamping here prevents a slice-bounds panic.
	headLen := min(spillPreviewRunes, runes)
	tailLen := min(spillTailRunes, runes-headLen)

	tokenEstimate := runes / 4 // rough: 1 token ≈ 4 runes for mixed text

	// Short content: a head/tail split makes no sense — keep a plain pointer.
	if headLen == runes {
		return fmt.Sprintf(
			"## Tool output saved to file\n"+
				"Full output: %d tokens (≈%d chars), saved at:\n%s\n\n"+
				"Use the file tool `read` on that path if you need the content again.",
			tokenEstimate, runes, filePath,
		), filePath
	}

	head := string(runesSlice[:headLen])
	tail := string(runesSlice[runes-tailLen:])
	omitted := runes - headLen - tailLen

	return fmt.Sprintf(
		"## Tool output spilled to file\n"+
			"Full output: %d tokens (≈%d chars), saved at:\n%s\n\n"+
			"Head (first %d chars):\n```\n%s...\n```\n\n"+
			"[%d chars omitted in the middle]\n\n"+
			"Tail (last %d chars):\n```\n...%s\n```\n\n"+
			"To read more, use the file tool `read` on that path with a start/end line range — fetch only the lines you need, not the whole file.",
		tokenEstimate, runes, filePath, headLen, head, omitted, tailLen, tail,
	), filePath
}

// spillCleanupInterval is the minimum gap between two cleanup scans.
const spillCleanupInterval = 10 * time.Minute

var (
	spillCleanupMu   sync.Mutex
	spillCleanupLast time.Time
)

// spillCleanupDue reports whether a cleanup scan is worth running now and
// marks it as started.
func spillCleanupDue() bool {
	spillCleanupMu.Lock()
	defer spillCleanupMu.Unlock()
	now := time.Now()
	if now.Sub(spillCleanupLast) < spillCleanupInterval {
		return false
	}
	spillCleanupLast = now
	return true
}

// cleanupSpillFiles removes spill files older than TTL. Called lazily on each
// new spill (rate-limited by spillCleanupDue) to avoid a separate goroutine
// or timer.
func cleanupSpillFiles() {
	// Rate-limit: the directory scan is cheap but this runs on every tool
	// result, and a busy run spills hundreds of times.
	if !spillCleanupDue() {
		return
	}
	dir := spillDir()
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-spillTTL)
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		if info.ModTime().Before(cutoff) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
