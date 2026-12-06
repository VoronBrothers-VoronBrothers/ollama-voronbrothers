package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ollama/ollama/agent"
)

func TestHibernateName(t *testing.T) {
	tool := &Hibernate{}
	if tool.Name() != "hibernate" {
		t.Fatalf("Name() = %q, want hibernate", tool.Name())
	}
}

func TestHibernateRequiresWakeNote(t *testing.T) {
	tool := &Hibernate{}
	_, err := tool.Execute(context.Background(), agent.ToolContext{Model: "m"}, map[string]any{
		"wake_after_minutes": 5,
	})
	if err == nil || !strings.Contains(err.Error(), "wake_note") {
		t.Fatalf("expected wake_note error, got %v", err)
	}
}

func TestHibernateRejectsBadDelay(t *testing.T) {
	tool := &Hibernate{}
	_, err := tool.Execute(context.Background(), agent.ToolContext{Model: "m"}, map[string]any{
		"wake_note":          "note",
		"wake_after_minutes": "abc",
	})
	if err == nil {
		t.Fatal("expected error for non-numeric delay")
	}
}

func TestHibernateRequiresModel(t *testing.T) {
	tool := &Hibernate{}
	_, err := tool.Execute(context.Background(), agent.ToolContext{}, map[string]any{
		"wake_note":          "note",
		"wake_after_minutes": 5,
	})
	if err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("expected model error, got %v", err)
	}
}

func TestHibernateNegativeDelayNoWatcher(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	tool := &Hibernate{}
	res, err := tool.Execute(context.Background(), agent.ToolContext{Model: "test-model"}, map[string]any{
		"wake_note":          "resume here",
		"wake_after_minutes": -1,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Hibernate == nil {
		t.Fatal("expected Hibernate result")
	}
	if !res.Hibernate.WakeAt.IsZero() {
		t.Fatalf("WakeAt should be zero for negative delay, got %v", res.Hibernate.WakeAt)
	}
	// Snapshot must exist (manual relaunch path keeps it).
	snapPath := filepath.Join(dir, ".ollama", "hibernate", res.Hibernate.ID+".json")
	if _, err := os.Stat(snapPath); err != nil {
		t.Fatalf("snapshot not written: %v", err)
	}
	// No watcher script for negative delay.
	scripts, _ := filepath.Glob(filepath.Join(dir, ".ollama", "hibernate", "*.sh"))
	if len(scripts) != 0 {
		t.Fatalf("watcher script should not exist for negative delay: %v", scripts)
	}
	if !strings.Contains(res.Content, "manual relaunch") {
		t.Fatalf("content should mention manual relaunch: %q", res.Content)
	}
}

func TestHibernateWritesSnapshotAndResult(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	tool := &Hibernate{}
	res, err := tool.Execute(context.Background(), agent.ToolContext{Model: "test-model", WorkingDir: dir}, map[string]any{
		"wake_note":          "task X at step 3, file /tmp/x.txt",
		"wake_after_minutes": 60,
		"wake_in_tmux":       true,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Hibernate == nil {
		t.Fatal("expected Hibernate result")
	}
	if res.Hibernate.ID == "" {
		t.Fatal("expected non-empty ID")
	}
	if !ValidHibernateID(res.Hibernate.ID) {
		t.Fatalf("ID %q is not a valid hibernate id", res.Hibernate.ID)
	}
	if res.Hibernate.WakeAt.IsZero() {
		t.Fatal("WakeAt should be set for positive delay")
	}
	if !strings.Contains(res.Hibernate.WakePrompt, "task X at step 3") {
		t.Fatalf("wake prompt should carry the note: %q", res.Hibernate.WakePrompt)
	}
	// Snapshot on disk round-trips.
	snapPath := filepath.Join(dir, ".ollama", "hibernate", res.Hibernate.ID+".json")
	data, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	var snap hibernateSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatalf("snapshot not valid JSON: %v", err)
	}
	if snap.Model != "test-model" || snap.Message != "task X at step 3, file /tmp/x.txt" {
		t.Fatalf("snapshot mismatch: %+v", snap)
	}
	if !snap.Tmux {
		t.Fatal("snapshot should record tmux=true")
	}
	// Watcher script exists and mentions the tmux session name.
	scriptPath := filepath.Join(dir, ".ollama", "hibernate", res.Hibernate.ID+".sh")
	script, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatalf("watcher script missing: %v", err)
	}
	if !strings.Contains(string(script), "hibernate-"+res.Hibernate.ID) {
		t.Fatal("watcher script should reference the tmux session name")
	}
	if !strings.Contains(string(script), "tui") {
		t.Fatal("watcher script should relaunch via tui")
	}
}

func TestHibernateWakePromptFormat(t *testing.T) {
	snap := hibernateSnapshot{
		ID:      "20261206-153600-123456",
		Model:   "m",
		Message: "continue task",
		HeldAt:  time.Date(2026, 12, 6, 15, 36, 0, 0, time.Local),
		WakeAt:  time.Date(2026, 12, 6, 17, 36, 0, 0, time.Local),
	}
	prompt := HibernateWakePrompt(ViewFromSnapshot(snap), time.Date(2026, 12, 6, 17, 36, 5, 0, time.Local))
	if !strings.HasPrefix(prompt, "[hibernate wake 20261206-153600-123456]") {
		t.Fatalf("prompt prefix wrong: %q", prompt)
	}
	if !strings.Contains(prompt, "2026-12-06 15:36:00") {
		t.Fatalf("prompt should carry hibernation time: %q", prompt)
	}
	if !strings.Contains(prompt, "2026-12-06 17:36:05") {
		t.Fatalf("prompt should carry wake time: %q", prompt)
	}
	if !strings.Contains(prompt, "continue task") {
		t.Fatalf("prompt should carry the note: %q", prompt)
	}
}

func TestSweepStaleHibernateSnapshots(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour)
	fresh := now.Add(-time.Hour)

	write := func(name string, mod time.Time) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	write("old.json", old)
	write("old.sh", old)
	write("old.log", old)
	write("fresh.json", fresh)
	write("keep.txt", old) // unrelated file must survive

	removed := SweepStaleHibernateSnapshots(dir, now)
	if removed != 3 {
		t.Fatalf("removed = %d, want 3", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "fresh.json")); err != nil {
		t.Fatal("fresh snapshot should survive")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Fatal("unrelated file should survive")
	}
}

func TestValidHibernateID(t *testing.T) {
	if !ValidHibernateID("20261206-153600-123456") {
		t.Fatal("valid id rejected")
	}
	if ValidHibernateID("20261206-153600") {
		t.Fatal("short id accepted")
	}
	if ValidHibernateID("abc") {
		t.Fatal("garbage accepted")
	}
	if ValidHibernateID("") {
		t.Fatal("empty accepted")
	}
}
