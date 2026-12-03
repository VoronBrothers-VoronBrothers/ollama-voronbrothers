package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"time"
)

// Panic insurance for long unattended runs.
//
// Goal: a multi-hour autonomous session must never die because one code path
// panicked. Two rules:
//  1. every goroutine that runs agent code recovers and turns the panic into a
//     normal error (the run fails, the TUI stays usable);
//  2. every recovered panic is persisted to disk with a stack trace, because
//     nobody is watching the terminal at 4am.
//
// The log lives in ~/.ollama/agent/crashes/crash-<ts>-<component>.log and is
// rotated (keepPanicLogs newest files).

const (
	panicLogDirName = "crashes"
	keepPanicLogs   = 20
)

// panicLogDir returns ~/.ollama/agent/crashes (created on demand).
// Returns "" when the home directory is unavailable — logging is best effort
// and must never be the reason a run fails.
func panicLogDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	dir := filepath.Join(home, ".ollama", "agent", panicLogDirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return ""
	}
	return dir
}

// RecoverPanic is meant to be used directly as a deferred call:
//
//	func f() (err error) {
//	    defer RecoverPanic(&err, "agent.run")
//	    ...
//	}
//
// recover() only works when it is called directly by the deferred function, so
// this must be the deferred function itself — not a closure that calls it.
// A panic becomes a *PanicError (logged to disk); a non-panicking call leaves
// *errp untouched.
func RecoverPanic(errp *error, component string) {
	r := recover()
	if r == nil || errp == nil {
		return
	}
	*errp = newPanicError(r, component, *errp)
}

// NewPanicError builds, logs and returns the error for a recovered panic
// value. It exists for callers outside package agent (TUI, sub-agents) that
// must recover inside a closure — where they cannot use RecoverPanic directly —
// but still want the crash written to the shared crash log.
func NewPanicError(r any, component string) error {
	return newPanicError(r, component, nil)
}

// newPanicError builds, logs and wraps a recovered panic value. Kept separate
// from RecoverPanic so callers that need a closure (to also restore state) can
// still obtain the same error type and crash log.
func newPanicError(r any, component string, prior error) error {
	stack := debug.Stack()
	path := writePanicLog(component, r, stack)
	pe := &PanicError{Component: component, Value: r, Stack: stack, LogPath: path}
	if prior != nil {
		return fmt.Errorf("%w (during unwinding: %v)", pe, prior)
	}
	return pe
}

// PanicError carries a recovered panic value with its stack and the path of
// the crash log that holds it on disk.
type PanicError struct {
	Component string
	Value     any
	Stack     []byte
	LogPath   string
}

func (e *PanicError) Error() string {
	where := ""
	if e.LogPath != "" {
		where = "; stack saved to " + e.LogPath
	}
	return fmt.Sprintf("internal panic in %s: %v%s", e.Component, e.Value, where)
}

// writePanicLog writes one crash file and trims old ones. Returns the path, or
// "" when logging was impossible.
func writePanicLog(component string, value any, stack []byte) string {
	dir := panicLogDir()
	if dir == "" {
		return ""
	}
	name := fmt.Sprintf("crash-%s-%s.log", time.Now().Format("20060102-150405"), sanitizeComponent(component))
	path := filepath.Join(dir, name)
	body := fmt.Sprintf("time: %s\ncomponent: %s\npanic: %v\n\ngoroutine stack:\n%s",
		time.Now().Format(time.RFC3339), component, value, stack)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		return ""
	}
	prunePanicLogs(dir)
	return path
}

// prunePanicLogs keeps only the newest keepPanicLogs files in dir.
func prunePanicLogs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) <= keepPanicLogs {
		return
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) <= keepPanicLogs {
		return
	}
	// Timestamp in the name sorts lexicographically == chronologically.
	sort.Strings(names)
	for _, n := range names[:len(names)-keepPanicLogs] {
		os.Remove(filepath.Join(dir, n))
	}
}

// sanitizeComponent makes a component string safe for a file name.
func sanitizeComponent(s string) string {
	if s == "" {
		return "unknown"
	}
	out := make([]rune, 0, len(s))
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			out = append(out, r)
		default:
			out = append(out, '_')
		}
	}
	return string(out)
}
