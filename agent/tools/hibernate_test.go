package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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

func TestHibernateZeroDelayWakesViaWatcher(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	noTmuxWaitPane(t)
	tool := &Hibernate{}
	res, err := tool.Execute(context.Background(), agent.ToolContext{Model: "test-model", WorkingDir: dir}, map[string]any{
		"wake_note":          "zero-delay wake test",
		"wake_after_minutes": 0,
	})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.Hibernate == nil {
		t.Fatal("expected Hibernate result")
	}
	// wake_at must be set (== held_at, no delay) so the watcher's TARGET is now.
	if res.Hibernate.WakeAt.IsZero() {
		t.Fatal("WakeAt should be set for zero delay")
	}
	snapPath := filepath.Join(dir, ".ollama", "hibernate", res.Hibernate.ID+".json")
	data, err := os.ReadFile(snapPath)
	if err != nil {
		t.Fatalf("snapshot missing: %v", err)
	}
	var snap hibernateSnapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatalf("snapshot not valid JSON: %v", err)
	}
	if snap.WakeAt.Sub(snap.HeldAt) > time.Second || snap.WakeAt.Before(snap.HeldAt) {
		t.Fatalf("WakeAt should equal HeldAt for zero delay, got %+v", snap)
	}
	// A watcher script MUST exist — this is the bug that made wake=0 a dead sleep.
	scripts, _ := filepath.Glob(filepath.Join(dir, ".ollama", "hibernate", res.Hibernate.ID+".sh"))
	if len(scripts) != 1 {
		t.Fatalf("watcher script missing for zero delay: %v", scripts)
	}
	scriptData, err := os.ReadFile(scripts[0])
	if err != nil {
		t.Fatalf("cannot read watcher script: %v", err)
	}
	targetUnix := snap.WakeAt.Unix()
	if !strings.Contains(string(scriptData), fmt.Sprintf("TARGET=%d", targetUnix)) {
		t.Fatalf("watcher TARGET should equal WakeAt unix (%d):\n%s", targetUnix, scriptData)
	}
	// Observability: the watcher must log its progress to <id>.log in both
	// modes and capture tmux new-session failures there (2026-12-07 fix).
	if !strings.Contains(string(scriptData), ">> \"$LOG\"") {
		t.Fatalf("watcher should write its progress to $LOG:\n%s", scriptData)
	}
	if !strings.Contains(string(scriptData), "new-session FAILED") {
		t.Fatalf("watcher should log tmux new-session failures:\n%s", scriptData)
	}
	// set -u hygiene: every $VAR referenced in the rendered script must be
	// assigned earlier in it (an undefined var kills the watcher at runtime —
	// a silent-dead-wake failure mode this test exists to prevent).
	if out, err := exec.Command("bash", "-n", scripts[0]).CombinedOutput(); err != nil {
		t.Fatalf("watcher script does not parse (set -u landmine?): %v\n%s", err, out)
	}
	if !strings.Contains(res.Content, "immediate") {
		t.Fatalf("content should describe immediate wake: %q", res.Content)
	}
	// This is a unit test: cancel the sleep so the watcher exits on its own.
	// Deleting the snapshot trips the watcher's cancel gate, which then removes
	// its own .sh (for wake=0 it may instead fire instantly and relaunch —
	// either way the files must not outlive the test).
	if err := os.Remove(snapPath); err != nil {
		t.Fatalf("cannot remove snapshot: %v", err)
	}
	waitFor(t, 5*time.Second, func() bool {
		_, err := os.Stat(scripts[0])
		return os.IsNotExist(err)
	})
	if _, err := os.Stat(scripts[0]); !os.IsNotExist(err) {
		t.Fatalf("watcher script not cleaned up after cancel: %v", err)
	}
}

func TestHibernateNegativeDelayNoWatcher(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	noTmuxWaitPane(t)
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
	noTmuxWaitPane(t)
	tool := &Hibernate{}
	// This is a unit test, but wake_after_minutes=60 means the watcher sleeps
	// an hour — it MUST NOT be spawned for real. Swap in a no-op and restore:
	// otherwise every run leaves a detached .sh in /tmp (the old behaviour).
	realSpawn := spawnHibernateWatcher
	spawnedScripts := 0
	spawnHibernateWatcher = func(dir string, snap hibernateSnapshot, workDir string) error {
		spawnedScripts++
		// Materialise the script WITHOUT executing it so assertions below still
		// see the generated watcher; cancel gate never runs (no process).
		return writeWatcherScriptOnly(dir, snap, workDir)
	}
	t.Cleanup(func() { spawnHibernateWatcher = realSpawn })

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
	if spawnedScripts != 1 {
		t.Fatalf("spawnHibernateWatcher called %d times, want 1", spawnedScripts)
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

// waitFor polls cond until it holds or the timeout expires (test cleanup).
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestHibernateWatcherTmuxUsesArgv guards the 2026-12-06 "second half never
// comes up" bug: `tmux new-session -d -s S '<one quoted string>'` makes tmux
// run the string through the tmux server's own `sh -c`, where the watcher's
// EXE/MODEL/PROMPT variables do not exist. The pane then died instantly and
// nothing was relaunched. The launch must therefore use the argv form
// (`-- "$EXE" tui "$MODEL" "$PROMPT"`), which tmux execs directly.
func TestHibernateWatcherTmuxUsesArgv(t *testing.T) {
	snap := hibernateSnapshot{
		ID:      "20261206-150405-123456",
		Model:   "fox",
		Message: "resume the build",
		HeldAt:  time.Date(2026, 12, 6, 15, 4, 5, 0, time.Local),
		WakeAt:  time.Date(2026, 12, 6, 16, 4, 5, 0, time.Local),
		Tmux:    true,
	}
	script, err := renderHibernateWatcherScript(snap)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if !strings.Contains(script, `tmux new-session -d -s "$SESSION" -- "$EXE" tui "$MODEL" "$PROMPT"`) {
		t.Fatalf("tmux launch must use the argv form so no shell re-expands the vars:\n%s", script)
	}
	// The old, broken form must be gone for good.
	if strings.Contains(script, `new-session -d -s "$SESSION" '`) {
		t.Fatalf("tmux launch still passes a single sh -c string:\n%s", script)
	}
}

// noTmuxWaitPane is a stub for startWaitSession: unit tests must never create
// real tmux sessions (they would outlive the test run on the user's server).
func noTmuxWaitPane(t *testing.T) {
	t.Helper()
	realStart := startWaitSession
	startWaitSession = func(hibernateSnapshot) error { return nil }
	t.Cleanup(func() { startWaitSession = realStart })
}

// TestHibernateWaitPaneCreatedAtArmTime guards the "attach and just wait"
// requirement: the visible tmux pane must exist the moment hibernate is called
// (with a countdown), and the watcher must respawn that same pane at wake time
// instead of creating a second session.
func TestHibernateWaitPaneCreatedAtArmTime(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	noTmuxWaitPane(t)

	// 1) The wait script itself: countdown loop, cancel gate, no stray vars.
	snap := hibernateSnapshot{
		ID:      "20261206-150405-123456",
		Model:   "fox",
		Message: "resume the build",
		HeldAt:  time.Date(2026, 12, 6, 15, 4, 5, 0, time.Local),
		WakeAt:  time.Date(2026, 12, 6, 16, 4, 5, 0, time.Local),
		Tmux:    true,
	}
	waitScript := renderHibernateWaitScript(snap)
	for _, want := range []string{"hibernating: model", "Scheduled wake", "Waiting:", `-f "$SNAP"`, "TARGET="} {
		if !strings.Contains(waitScript, want) {
			t.Fatalf("wait script missing %q:\n%s", want, waitScript)
		}
	}

	// 2) The watcher respawns the existing pane, it does not kill the session.
	watcher, err := renderHibernateWatcherScript(snap)
	if err != nil {
		t.Fatalf("render watcher: %v", err)
	}
	if !strings.Contains(watcher, `tmux respawn-pane -k -t "$SESSION" -- "$EXE" tui "$MODEL" "$PROMPT"`) {
		t.Fatalf("watcher must respawn the wait pane at wake time:\n%s", watcher)
	}

	// 3) Exit code of the rendered scripts must parse under bash -n.
	for name, content := range map[string]string{"wait": waitScript, "watcher": watcher} {
		path := filepath.Join(dir, name+".sh")
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if out, err := exec.Command("bash", "-n", path).CombinedOutput(); err != nil {
			t.Fatalf("%s script does not parse: %v\n%s", name, err, out)
		}
	}
}

// TestWakeLaunchArgsPerBinary guards the lama-vs-ollama relaunch mismatch:
// `lama MODEL PROMPT` (no `tui` subcommand) vs `ollama tui MODEL PROMPT`.
// A wrong form means the wake pane exits instantly and the sleep never resumes.
func TestWakeLaunchArgsPerBinary(t *testing.T) {
	if got := wakeLaunchArgs("/usr/local/bin/lama"); got != `"$EXE" "$MODEL" "$PROMPT"` {
		t.Fatalf("lama launch args = %q", got)
	}
	for _, exe := range []string{"/usr/local/bin/ollama", "/tmp/ollama-patched", "ollama"} {
		if got := wakeLaunchArgs(exe); got != `"$EXE" tui "$MODEL" "$PROMPT"` {
			t.Fatalf("%s launch args = %q", exe, got)
		}
	}
}
