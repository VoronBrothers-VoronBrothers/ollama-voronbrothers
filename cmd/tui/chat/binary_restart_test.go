package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashFileDiffersForDifferentContent(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a")
	b := filepath.Join(dir, "b")
	if err := os.WriteFile(a, []byte("old"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(b, []byte("new"), 0o755); err != nil {
		t.Fatal(err)
	}
	ha, err := hashFile(a)
	if err != nil {
		t.Fatalf("hashFile(a): %v", err)
	}
	hb, err := hashFile(b)
	if err != nil {
		t.Fatalf("hashFile(b): %v", err)
	}
	if ha == hb {
		t.Fatal("hashes must differ for different content")
	}
	ha2, err := hashFile(a)
	if err != nil {
		t.Fatalf("hashFile(a) again: %v", err)
	}
	if ha != ha2 {
		t.Fatal("hash must be stable for the same file")
	}
}

func TestBinaryReplacedFalseWhenNoReplacement(t *testing.T) {
	// In a test binary, /proc/self/exe == os.Executable(), so no replacement
	// is expected. Guard against a false positive that would re-exec loops.
	if binaryReplaced() {
		t.Fatal("binaryReplaced must be false when the running binary is the on-disk one")
	}
}

func TestReexecArgsForLamaAndOllama(t *testing.T) {
	// The arg shape is the only thing distinguishing lama from ollama tui.
	// Assert the helper exists and does not panic on empty prompt.
	if err := reexecNewBinary("", ""); err == nil {
		t.Fatal("reexecNewBinary with no model must error, not exec")
	}
}

func TestNewBinaryInfoNonEmpty(t *testing.T) {
	if strings.TrimSpace(newBinaryInfo()) == "" {
		t.Fatal("newBinaryInfo must report something")
	}
}
