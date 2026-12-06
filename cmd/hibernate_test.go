package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	agenttools "github.com/ollama/ollama/agent/tools"
)

func newTestCobraCmd() *cobra.Command { return &cobra.Command{} }

func TestHibernateCancelHandlerListsAndCancels(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	snapDir := filepath.Join(dir, ".ollama", "hibernate")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := "20261206-153600-123456"
	snapPath := filepath.Join(snapDir, id+".json")
	if err := os.WriteFile(snapPath, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	// No args → list.
	cmd := newTestCobraCmd()
	if err := hibernateCancelHandler(cmd, nil); err != nil {
		t.Fatalf("list: %v", err)
	}

	// Cancel by id.
	if err := hibernateCancelHandler(cmd, []string{id}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := os.Stat(snapPath); !os.IsNotExist(err) {
		t.Fatal("snapshot should be removed after cancel")
	}

	// Cancel unknown id → error (the only snapshot was already cancelled).
	if err := hibernateCancelHandler(cmd, []string{"nope"}); err == nil {
		t.Fatal("expected error for unknown id")
	}

	// Empty dir → "No pending hibernations."
	other := t.TempDir()
	t.Setenv("HOME", other)
	if err := hibernateCancelHandler(cmd, nil); err != nil {
		t.Fatalf("empty: %v", err)
	}
}

func TestHibernateCancelHandlerAll(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	snapDir := filepath.Join(dir, ".ollama", "hibernate")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"20261206-153600-111111", "20261206-153601-222222"} {
		if err := os.WriteFile(filepath.Join(snapDir, id+".json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := newTestCobraCmd()
	if err := hibernateCancelHandler(cmd, []string{"all"}); err != nil {
		t.Fatalf("cancel all: %v", err)
	}
	entries, _ := os.ReadDir(snapDir)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			t.Fatalf("snapshot %s should be gone", e.Name())
		}
	}
}

func TestHibernateToolDirIsHomeBased(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if got := agenttools.HibernateDir(); got != filepath.Join(dir, ".ollama", "hibernate") {
		t.Fatalf("HibernateDir() = %q", got)
	}
}
