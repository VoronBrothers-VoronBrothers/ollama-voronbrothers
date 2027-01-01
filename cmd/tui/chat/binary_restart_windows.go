//go:build windows

package chat

import "errors"

// Windows cannot re-exec in place reliably (the new .exe replaces the old
// one while the process runs); new_context falls back to the in-process
// reset there.
func binaryReplaced() bool { return false }

func reexecNewBinary(model, prompt string) error {
	return errors.New("binary re-exec is not supported on Windows")
}

func newBinaryInfo() string { return "binary: re-exec unsupported on Windows" }
