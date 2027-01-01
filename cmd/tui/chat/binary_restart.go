//go:build !windows

package chat

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// binaryReplaced reports whether the file at os.Executable() differs from the
// binary the running process was started from. voron-build.sh replaces the
// installed binary with an atomic mv, so the running process keeps the old
// inode while the path now points at a new build. Hashing both sides is the
// only reliable check: ldflags version strings can be missing or duplicated.
//
// The running binary is hashed via /proc/self/exe itself, NOT via the path
// readlink returns: for a replaced binary readlink yields
// "/usr/local/bin/lama (deleted)", which does not exist and cannot be
// opened — hashing that path errored, so the check fell back to false and
// new_context silently did an in-process reset with the OLD parser.
//
// Errors are treated as "no replacement": if we cannot prove a new binary is
// present, fall back to the in-process reset instead of re-execing blindly.
// This also makes the check safe in tests and on unusual filesystems.
func binaryReplaced() bool {
	exe, err := os.Executable()
	if err != nil {
		return false
	}
	// Opening /proc/self/exe follows the kernel symlink to the running inode
	// (deleted or not) and is the only reliable source for the old binary.
	selfHash, err := hashFile("/proc/self/exe")
	if err != nil {
		return false
	}
	exeHash, err := hashFile(exe)
	if err != nil {
		return false
	}
	return selfHash != exeHash
}

func hashFile(path string) ([32]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return [32]byte{}, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return [32]byte{}, err
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// reexecNewBinary replaces the current process with the new binary at
// os.Executable(), keeping the same PID and terminal. The new process starts
// with the same model and prompt, so it re-runs the full TUI startup:
// fresh env, skills, MCP tools and system prompt. Returns an error only if
// the exec itself fails (the caller should then fall back to an in-process
// reset rather than losing the session).
func reexecNewBinary(model, prompt string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	var args []string
	switch strings.ToLower(filepath.Base(exe)) {
	case "lama":
		args = []string{exe, model, prompt}
	default:
		args = []string{exe, "tui", model, prompt}
	}
	if prompt == "" {
		args = args[:len(args)-1]
	}
	if model == "" {
		return errors.New("no model to relaunch with")
	}
	return syscall.Exec(exe, args, os.Environ())
}

func newBinaryInfo() string {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("binary: %v", err)
	}
	self, err := os.Readlink("/proc/self/exe")
	if err != nil {
		return fmt.Sprintf("binary: %s", exe)
	}
	// Strip the kernel's " (deleted)" suffix before comparing: the paths are
	// the same file in the no-replacement case even when the running binary
	// was replaced by an atomic mv.
	return fmt.Sprintf("binary: running=%s, on disk=%s (replaced=%v)", self, exe, binaryReplaced())
}
