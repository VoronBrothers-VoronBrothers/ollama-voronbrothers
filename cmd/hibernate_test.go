package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agenttools "github.com/ollama/ollama/agent/tools"
)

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
	if err := HibernateCancelHandler(nil, false); err != nil {
		t.Fatalf("list: %v", err)
	}

	// Cancel by id.
	if err := HibernateCancelHandler([]string{id}, false); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if _, err := os.Stat(snapPath); !os.IsNotExist(err) {
		t.Fatal("snapshot should be removed after cancel")
	}

	// Cancel unknown id → error (the only snapshot was already cancelled).
	if err := HibernateCancelHandler([]string{"nope"}, false); err == nil {
		t.Fatal("expected error for unknown id")
	}

	// Empty dir → "No pending hibernations."
	other := t.TempDir()
	t.Setenv("HOME", other)
	if err := HibernateCancelHandler(nil, false); err != nil {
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
	if err := HibernateCancelHandler([]string{"all"}, false); err != nil {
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

// TestHibernateCancelKeepNote: --keep-note renames the snapshot instead of
// deleting it, so the wake note (the only record of where the work stopped)
// survives, while the watcher's `-f $SNAP` gate still trips.
func TestHibernateCancelKeepNote(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	snapDir := filepath.Join(dir, ".ollama", "hibernate")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	id := "20261206-153600-333333"
	snap := `{"id":"` + id + `","model":"fox","message":"step 3 of build","held_at":"2026-12-06T15:36:00Z","wake_at":"2026-12-06T16:36:00Z","tmux":true}`
	if err := os.WriteFile(filepath.Join(snapDir, id+".json"), []byte(snap), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := HibernateCancelHandler([]string{id}, true); err != nil {
		t.Fatalf("cancel keep-note: %v", err)
	}
	if _, err := os.Stat(filepath.Join(snapDir, id+".json")); !os.IsNotExist(err) {
		t.Fatal("original snapshot should be renamed away")
	}
	kept, err := os.ReadFile(filepath.Join(snapDir, id+".cancelled.json"))
	if err != nil {
		t.Fatalf("kept note missing: %v", err)
	}
	if !strings.Contains(string(kept), "step 3 of build") {
		t.Fatalf("kept note lost the message: %s", kept)
	}
	// The sweep must eventually collect renamed files too.
	if n := agenttools.SweepStaleHibernateSnapshots(snapDir, time.Now().Add(8*24*time.Hour)); n != 1 {
		t.Fatalf("sweep removed %d files, want 1", n)
	}
}
