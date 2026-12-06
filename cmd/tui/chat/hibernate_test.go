package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	agenttools "github.com/ollama/ollama/agent/tools"
)

func TestConsumeHibernateWakeParsesAndDeletes(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)

	id := "20261206-153600-123456"
	snap := agenttools.HibernateSnapshotView{
		ID:      id,
		Model:   "test-model",
		Message: "resume task Z",
		HeldAt:  time.Now(),
	}
	snapDir := filepath.Join(dir, ".ollama", "hibernate")
	if err := os.MkdirAll(snapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{
		"id":      id,
		"model":   "test-model",
		"message": "resume task Z",
		"held_at": snap.HeldAt,
		"tmux":    true,
	})
	snapPath := filepath.Join(snapDir, id+".json")
	if err := os.WriteFile(snapPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	prompt := "[hibernate wake " + id + "] You were hibernated at 2026-12-06 15:36:00. Woken at 2026-12-06 17:36:00.\n\nresume task Z"
	wake := consumeHibernateWake(prompt)
	if wake == nil {
		t.Fatal("expected a hibernate wake")
	}
	if wake.ID != id {
		t.Fatalf("ID = %q, want %q", wake.ID, id)
	}
	if !strings.Contains(wake.Prompt, "resume task Z") {
		t.Fatalf("prompt should carry the note: %q", wake.Prompt)
	}
	if _, err := os.Stat(snapPath); !os.IsNotExist(err) {
		t.Fatal("snapshot should be consumed (deleted)")
	}
}

func TestConsumeHibernateWakeIgnoresOtherPrompts(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	if wake := consumeHibernateWake("hello"); wake != nil {
		t.Fatal("ordinary prompt must not be treated as a wake")
	}
	if wake := consumeHibernateWake(""); wake != nil {
		t.Fatal("empty prompt must not be treated as a wake")
	}
	if wake := consumeHibernateWake("[hibernate wake bad-id] x"); wake != nil {
		t.Fatal("invalid id must not be treated as a wake")
	}
}

func TestConsumeHibernateWakeWithoutSnapshot(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	// No snapshot on disk: the prompt itself still carries the note.
	prompt := "[hibernate wake 20261206-153600-123456] You were hibernated at X. Woken at Y.\n\nnote text"
	wake := consumeHibernateWake(prompt)
	if wake == nil {
		t.Fatal("expected a hibernate wake even without snapshot")
	}
	if !strings.Contains(wake.Prompt, "note text") {
		t.Fatalf("prompt should be preserved: %q", wake.Prompt)
	}
}
