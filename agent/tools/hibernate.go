package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

// Hibernate lets the model release its own VRAM/RAM: the tool writes a
// sleep-note snapshot under ~/.ollama/hibernate/ (the model never chooses the
// path), marks the running model as hibernated in `ollama ps`, spawns a
// DETACHED watcher process that survives the TUI's exit, and asks the caller
// (TUI) to quit like ctrl+d pressed twice. After the delay the watcher
// relaunches `ollama tui <model> "<parsed wake note>"` — in tmux session
// hibernate-<timestamp> when tmux is available, otherwise in the background.
//
// The wake note is built by the tool (not by the relaunched model): the new
// session receives the parsed snapshot as its first message and never has to
// find or read files itself.
//
// No clutter: each sleep owns exactly one snapshot file plus one watcher
// script (both in ~/.ollama/hibernate/). The watcher removes its own script
// after launching; the snapshot is consumed (deleted) by the relaunched TUI
// at startup; a 7-day TTL sweep removes anything left over. Cancelling a
// sleep = deleting the snapshot file; the watcher checks for it before
// launching and skips a deleted sleep.
type Hibernate struct{}

// HibernateTimeFormat is the canonical human timestamp used for hibernate
// notes and tmux session names: year month day hour minute second.
const HibernateTimeFormat = "2006-01-02 15:04:05"

// hibernateTTL is how long an unconsumed snapshot survives before being swept.
const hibernateTTL = 7 * 24 * time.Hour

var hibernateIDPattern = regexp.MustCompile(`^[0-9]{8}-[0-9]{6}-[0-9]{6}$`)

func (t *Hibernate) Name() string { return "hibernate" }

func (t *Hibernate) Description() string {
	return "Release your own VRAM/RAM and hibernate: your wake note is saved to a snapshot, this session quits (like ctrl+d pressed twice) freeing memory, and a detached watcher relaunches you after the delay with the parsed note as its first message. Use when another process needs the GPU/RAM. wake_note must contain everything future-you needs: task state, plan, file paths. wake_after_minutes: positive = wait that long, 0 = wake as soon as possible, negative = no auto-wake (the user relaunches manually). The relaunched session re-reads ~/.ollama/env by default (reload_env=true) so env edits made while you sleep apply; the ollama daemon is NOT restarted."
}

func (t *Hibernate) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("wake_note", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Your wake note for the relaunched session: what you were doing, where you stopped, what to do next, relevant paths. This exact text is parsed back and delivered to you — you will NOT need to read any files.",
	})
	props.Set("wake_after_minutes", api.ToolProperty{
		Type:        api.PropertyType{"number"},
		Description: "Minutes to sleep before waking. Positive = wait that long; 0 = wake ASAP; negative = no auto-wake (user relaunches manually).",
	})
	props.Set("wake_in_tmux", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "If true (default), the relaunched session runs in a visible tmux session named hibernate-<timestamp> so the user can attach and watch it. Set false for a silent background launch.",
	})
	props.Set("reload_env", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Default true: before relaunching, the watcher re-reads ~/.ollama/env and /etc/ollama/env so global variables edited while you slept are active in the new session (the ollama daemon is NOT restarted — other agents share it). Set false to keep exactly the environment this process had.",
	})
	return api.ToolFunction{
		Name:        t.Name(),
		Description: t.Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"wake_note", "wake_after_minutes"},
		},
	}
}

// hibernateSnapshot is the on-disk sleep note: one JSON object per file in
// ~/.ollama/hibernate/. The watcher reads it back; the TUI consumes it.
type hibernateSnapshot struct {
	ID        string    `json:"id"`
	Model     string    `json:"model"`
	Message   string    `json:"message"`
	HeldAt    time.Time `json:"held_at"`
	WakeAt    time.Time `json:"wake_at"`
	Tmux      bool      `json:"tmux"`
	// ReloadEnv (default true) makes the watcher export ~/.ollama/env +
	// /etc/ollama/env into the environment of the relaunched TUI, so global
	// variables edited while the model slept are picked up without a daemon
	// restart. Old snapshots (field absent) unmarshal to false → opt-out.
	ReloadEnv bool `json:"reload_env"`
}

func (h *hibernateSnapshot) fileName() string { return h.ID + ".json" }

func (h *hibernateSnapshot) scriptName() string { return h.ID + ".sh" }

// waitScriptName is the placeholder script the tmux wait pane runs while the
// model sleeps: it prints the sleep summary and a live countdown, and exits
// when the snapshot disappears (cancel) — otherwise the watcher respawns the
// pane at wake time.
func (h *hibernateSnapshot) waitScriptName() string { return h.ID + ".wait.sh" }

// HibernateDir is where sleep snapshots and watcher scripts live. Exported so
// the TUI startup sweep and tests share one location.
func HibernateDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "ollama-hibernate")
	}
	return filepath.Join(home, ".ollama", "hibernate")
}

func (t *Hibernate) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	message := strings.TrimSpace(asString(args["wake_note"]))
	if message == "" {
		return agent.ToolResult{}, errors.New("wake_note parameter is required (what future-you must know to continue)")
	}
	wakeMin := asFloat(args["wake_after_minutes"])
	if math.IsNaN(wakeMin) || math.IsInf(wakeMin, 0) {
		return agent.ToolResult{}, errors.New("wake_after_minutes must be a number (0 = wake ASAP, negative = no auto-wake)")
	}
	// A non-numeric string parses to 0 via asFloat — reject it explicitly so a
	// typo does not silently become "wake ASAP".
	if raw, ok := args["wake_after_minutes"].(string); ok {
		if _, err := fmt.Sscanf(strings.TrimSpace(raw), "%g", new(float64)); err != nil {
			return agent.ToolResult{}, errors.New("wake_after_minutes must be a number (0 = wake ASAP, negative = no auto-wake)")
		}
	}
	tmux := true
	if v, ok := args["wake_in_tmux"].(bool); ok {
		tmux = v
	}
	// reload_env (default ON): the relaunched TUI process re-reads ~/.ollama/env,
	// /etc/ollama/env and process env AT STARTUP. Nothing is injected here: a
	// fresh process only sees environment variables that existed when it was
	// spawned, so any mid-sleep edit of ~/.ollama/env must be exported into the
	// launch environment by the watcher (see renderHibernateWatcherScript) or
	// envconfig.Reload would still read the OLD values. The ollama daemon is
	// deliberately NOT restarted: other agents/models share it.
	reloadEnv := true
	if v, ok := args["reload_env"].(bool); ok {
		reloadEnv = v
	}

	model := strings.TrimSpace(toolCtx.Model)
	if model == "" {
		return agent.ToolResult{}, errors.New("tool context has no model name; cannot hibernate")
	}

	now := time.Now()
	id := now.Format("20060102-150405-000000")
	snap := hibernateSnapshot{
		ID:        id,
		Model:     model,
		Message:   message,
		HeldAt:    now,
		Tmux:      tmux,
		ReloadEnv: reloadEnv,
	}
	if wakeMin >= 0 {
		snap.WakeAt = now.Add(time.Duration(math.Round(wakeMin * float64(time.Minute))))
	}

	dir := HibernateDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return agent.ToolResult{}, fmt.Errorf("cannot create hibernate dir: %w", err)
	}
	snapPath := filepath.Join(dir, snap.fileName())
	if err := writeHibernateSnapshot(snapPath, snap); err != nil {
		return agent.ToolResult{}, err
	}

	// The TUI quits right after this tool returns and the runner may unload,
	// so even a zero delay needs a watcher: TARGET=now makes it wake
	// immediately. Only a negative delay means "manual relaunch, no watcher".
	if wakeMin >= 0 {
		if err := spawnHibernateWatcher(dir, snap, toolCtx.WorkingDir); err != nil {
			_ = os.Remove(snapPath)
			return agent.ToolResult{}, fmt.Errorf("cannot start wake watcher: %w", err)
		}
	}

	// Best-effort ps marker: ask the daemon to expire this model's runner via
	// the documented unload path (empty messages + keep_alive=0). Failure is
	// non-fatal — the TUI quitting right after frees the memory anyway.
	markHibernateInPs(model)

	sweepStaleHibernateSnapshots(dir, now)

	wakeDesc := "none (manual relaunch by the user; snapshot kept until then)"
	if wakeMin == 0 {
		wakeDesc = "ASAP (no delay)"
	} else if !snap.WakeAt.IsZero() {
		wakeDesc = snap.WakeAt.Format(HibernateTimeFormat)
	}
	content := fmt.Sprintf(
		"Hibernation armed at %s.\nSnapshot: %s\nWake: %s\nWatcher: %s\n"+
			"This session will now quit and free VRAM/RAM. When relaunched, your first message will be the parsed wake note.\n"+
			"To cancel: delete the snapshot file %s (or run `ollama hibernate-cancel`)",
		now.Format(HibernateTimeFormat), snapPath, wakeDesc,
		watcherDesc(wakeMin), snapPath)
	if snap.Tmux && wakeMin >= 0 {
		content += fmt.Sprintf("\nAttach to the waiting pane now: tmux attach -t %s (detach: ctrl+b d)",
			HibernateTmuxSessionName(id))
	}

	return agent.ToolResult{
		Content: content,
		Hibernate: &agent.ToolHibernate{
			ID:         id,
			Message:    message,
			WakeAt:     snap.WakeAt,
			WakePrompt: HibernateWakePrompt(ViewFromSnapshot(snap), now),
		},
	}, nil
}

func watcherDesc(wakeMin float64) string {
	switch {
	case wakeMin > 0:
		return "scheduled (detached; survives this TUI's exit)"
	case wakeMin == 0:
		return "immediate (watcher launched with no delay; survives this TUI's exit)"
	default:
		return "not scheduled (negative delay = manual relaunch)"
	}
}

func writeHibernateSnapshot(path string, snap hibernateSnapshot) error {
	raw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot encode snapshot: %w", err)
	}
	return os.WriteFile(path, append(raw, '\n'), 0o644)
}

// HibernateWakePrompt builds the text the relaunched session receives as its
// first user message: the parsed snapshot contents, not a pointer to them.
// The tool uses it for the ack; the watcher re-derives it at wake time (so
// the delivered note carries the REAL wake moment, not the planned one).
func HibernateWakePrompt(snap HibernateSnapshotView, wokeAt time.Time) string {
	var b strings.Builder
	b.WriteString("[hibernate wake " + snap.ID + "] ")
	b.WriteString("You were hibernated at " + snap.HeldAt.Format(HibernateTimeFormat) + ". ")
	b.WriteString("Woken at " + wokeAt.Format(HibernateTimeFormat) + ". ")
	if !snap.WakeAt.IsZero() {
		b.WriteString("Scheduled wake was " + snap.WakeAt.Format(HibernateTimeFormat) + ". ")
	}
	b.WriteString("Your wake note follows — continue the work it describes; you do not need to read any files.\n\n")
	b.WriteString(snap.Message)
	return b.String()
}

// markHibernateInPs sends the daemon an empty-messages keep_alive=0 request —
// the documented unload path (server ChatHandler: len(Messages)==0 &&
// KeepAlive==0 → expireRunner). Best effort only; errors are ignored.
func markHibernateInPs(modelName string) {
	client, err := api.ClientFromEnvironment()
	if err != nil {
		return
	}
	ka := api.Duration{Duration: 0}
	req := &api.ChatRequest{
		Model:     modelName,
		Messages:  []api.Message{},
		KeepAlive: &ka,
	}
	_ = client.Chat(context.Background(), req, func(api.ChatResponse) error { return nil })
}

// spawnHibernateWatcher writes <id>.sh and starts it fully detached (setsid),
// so it survives the TUI quitting microseconds later. The script:
//
//  1. sleeps until WakeAt (in bounded chunks);
//  2. checks the snapshot still exists — if the user deleted it (cancel),
//     removes its own script and exits;
//  3. builds the wake prompt with the REAL current time;
//  4. relaunches `ollama tui <model> "<wake prompt>"` in tmux session
//     hibernate-<timestamp> when tmux is available and requested, otherwise
//     in the background with output appended to <id>.log;
//  5. removes its own script (the snapshot is consumed by the TUI at startup).
//
// This variable allows tests to inject a stub instead of spawning real
// detached watchers (a real one with wake_after_minutes=60 would sleep an hour
// in /tmp long after the test ends).
// startWaitSession is injectable so tests never touch the real tmux server.
var startWaitSession = startHibernateWaitSession

var spawnHibernateWatcher = func(dir string, snap hibernateSnapshot, workDir string) error {
	script := filepath.Join(dir, snap.scriptName())
	content, err := renderHibernateWatcherScript(snap)
	if err != nil {
		return err
	}
	// Create the visible tmux pane NOW (not at wake time) so the user can
	// attach immediately and watch the countdown. Best effort: without tmux
	// the detached watcher + background relaunch still work as before.
	if snap.Tmux {
		_ = startWaitSession(snap)
	}
	return writeWatcherScriptAndStart(script, content, workDir)
}

// renderHibernateWaitScript builds the placeholder pane script: a header with
// the model, the scheduled wake time and the wake note, then a once-per-second
// countdown. It exits when the snapshot is deleted (cancel) or when its pane is
// respawned by the watcher at wake time (-k kills it).
func renderHibernateWaitScript(snap hibernateSnapshot) string {
	wakeAt := snap.WakeAt.Format(HibernateTimeFormat)
	if snap.WakeAt.IsZero() {
		wakeAt = "as soon as possible"
	}
	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("# ollama hibernate wait pane for sleep " + snap.ID + " (auto-generated)\n")
	b.WriteString("set -u\n")
	fmt.Fprintf(&b, "SNAP=%s\n", shellQuote(filepath.Join(HibernateDir(), snap.fileName())))
	fmt.Fprintf(&b, "WAITSCRIPT=%s\n", shellQuote(filepath.Join(HibernateDir(), snap.waitScriptName())))
	fmt.Fprintf(&b, "TARGET=%d\n", snap.WakeAt.Unix())
	fmt.Fprintf(&b, "MODEL=%s\n", shellQuote(snap.Model))
	fmt.Fprintf(&b, "WAKE_AT=%s\n", shellQuote(wakeAt))
	fmt.Fprintf(&b, "SESSION=%s\n", shellQuote(HibernateTmuxSessionName(snap.ID)))
	b.WriteString("printf '\\033[2J\\033[H'  # clear screen\n")
	b.WriteString("echo \"zZZ  hibernating: model $MODEL\"\n")
	b.WriteString("echo \"Scheduled wake: $WAKE_AT\"\n")
	b.WriteString("echo \"Pane: $SESSION  (detach: ctrl+b d, reattach: tmux attach -t $SESSION)\"\n")
	b.WriteString("echo\n")
	b.WriteString("echo 'Wake note:'\n")
	b.WriteString("sed -n '1,20p' \"$SNAP\" 2>/dev/null | sed 's/^/  /' || true\n")
	b.WriteString("echo\n")
	b.WriteString("trap 'rm -f \"$WAITSCRIPT\"; exit 0' TERM INT HUP\n")
	b.WriteString("while [ -f \"$SNAP\" ]; do\n")
	b.WriteString("  now=$(date +%s)\n")
	b.WriteString("  left=$(( TARGET - now ))\n")
	b.WriteString("  if [ \"$left\" -le 0 ]; then\n")
	b.WriteString("    echo \"Waiting for the watcher to relaunch this pane…\"\n")
	b.WriteString("  else\n")
	b.WriteString("    printf '\\rWaiting: %02d:%02d:%02d remaining ' $(( left/3600 )) $(( left%3600/60 )) $(( left%60 ))\n")
	b.WriteString("  fi\n")
	b.WriteString("  sleep 1\n")
	b.WriteString("done\n")
	b.WriteString("rm -f \"$WAITSCRIPT\"\n")
	b.WriteString("echo 'Sleep cancelled — closing this pane.'\n")
	return b.String()
}

// startHibernateWaitSession opens the visible tmux session immediately so the
// user can attach and wait instead of wondering whether the sleep is armed.
// Failure is non-fatal (no tmux → detached watcher still relaunches later).
func startHibernateWaitSession(snap hibernateSnapshot) error {
	if _, err := exec.LookPath("tmux"); err != nil {
		return err
	}
	dir := HibernateDir()
	script := filepath.Join(dir, snap.waitScriptName())
	if err := os.WriteFile(script, []byte(renderHibernateWaitScript(snap)), 0o755); err != nil {
		return err
	}
	session := HibernateTmuxSessionName(snap.ID)
	// A stale session with the same id would refuse new-session; replace it.
	_ = exec.Command("tmux", "kill-session", "-t", session).Run()
	out, err := exec.Command("tmux", "new-session", "-d", "-s", session, "--", "/bin/bash", script).CombinedOutput()
	if err != nil {
		_ = os.Remove(script)
		return fmt.Errorf("tmux new-session (%s) failed: %v: %s", session, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// wakeLaunchArgs is the command template the watcher uses to relaunch the
// model, written in terms of the watcher's own $EXE/$MODEL/$PROMPT variables.
// It must match the binary that armed the sleep: `ollama` takes
// `tui MODEL PROMPT`, while the `lama` launcher takes `MODEL PROMPT` (it has
// no `tui` subcommand). Getting this wrong relaunches nothing: the pane dies
// with an unknown-command error and the sleep looks like a silent hang.
func wakeLaunchArgs(exe string) string {
	if strings.EqualFold(filepath.Base(exe), "lama") {
		return "\"$EXE\" \"$MODEL\" \"$PROMPT\""
	}
	return "\"$EXE\" tui \"$MODEL\" \"$PROMPT\""
}

// renderHibernateWatcherScript builds the bash watcher text for a snapshot.
// Split out of spawnHibernateWatcher so tests can materialise (and inspect)
// the script without starting a detached process.
func renderHibernateWatcherScript(snap hibernateSnapshot) (string, error) {
	dir := HibernateDir()
	snapPath := filepath.Join(dir, snap.fileName())
	script := filepath.Join(dir, snap.scriptName())
	logPath := filepath.Join(dir, snap.ID+".log")
	session := HibernateTmuxSessionName(snap.ID)
	quote := shellQuote

	exe, err := os.Executable()
	if err != nil {
		exe = "ollama"
	}

	// The wake prompt is rebuilt by the watcher at wake time so the note tells
	// the TRUTH about when the wake happened (sleep can overshoot under load).
	// Baked fallback covers the unlikely case of the prompt build failing.
	fallbackPrompt := HibernateWakePrompt(ViewFromSnapshot(snap), snap.WakeAt)

	var b strings.Builder
	b.WriteString("#!/usr/bin/env bash\n")
	b.WriteString("# ollama hibernate watcher for sleep " + snap.ID + " (auto-generated; removes itself after launch)\n")
	b.WriteString("set -u\n")
	fmt.Fprintf(&b, "SNAP=%s\n", quote(snapPath))
	fmt.Fprintf(&b, "SCRIPT=%s\n", quote(script))
	fmt.Fprintf(&b, "MODEL=%s\n", quote(snap.Model))
	fmt.Fprintf(&b, "SESSION=%s\n", quote(session))
	fmt.Fprintf(&b, "EXE=%s\n", quote(exe))
	fmt.Fprintf(&b, "LOG=%s\n", quote(logPath))
	fmt.Fprintf(&b, "WAITSCRIPT=%s\n", quote(filepath.Join(dir, snap.waitScriptName())))
	fmt.Fprintf(&b, "TARGET=%d\n", snap.WakeAt.Unix())
	fmt.Fprintf(&b, "FALLBACK_PROMPT=%s\n", quote(fallbackPrompt))
	b.WriteString("while :; do\n")
	b.WriteString("  now=$(date +%s)\n")
	b.WriteString("  [ \"$now\" -ge \"$TARGET\" ] && break\n")
	b.WriteString("  left=$(( TARGET - now ))\n")
	b.WriteString("  [ \"$left\" -gt 30 ] && left=30\n")
	b.WriteString("  sleep \"$left\"\n")
	b.WriteString("done\n")
	// Cancel check: the user deleted the snapshot → skip the launch.
	b.WriteString("if [ ! -f \"$SNAP\" ]; then rm -f \"$SCRIPT\"; exit 0; fi\n")
	// reload_env (default): export ~/.ollama/env + /etc/ollama/env into the
	// launch environment so the relaunched TUI picks up global variables edited
	// while the model slept. The ollama daemon is NEVER restarted here: other
	// agents/models share it, and a restart would kill them. Only this new
	// process gets fresh env. Priority mirrors envconfig:
	// ~/.ollama/env > /etc/ollama/env (process env already inherited).
	if snap.ReloadEnv {
		home, _ := os.UserHomeDir()
		userEnvPath := filepath.Join(home, ".ollama", "env")
		sysEnvPath := "/etc/ollama/env"
		b.WriteString("load_env_file() {\n")
		b.WriteString("  f=\"$1\"\n")
		b.WriteString("  [ -f \"$f\" ] || return 0\n")
		b.WriteString("  while IFS= read -r line || [ -n \"$line\" ]; do\n")
		b.WriteString("    case \"$line\" in ''|\\#*) continue ;; esac\n")
		b.WriteString("    key=\"${line%%=*}\"; val=\"${line#*=}\"\n")
		b.WriteString("    [ -n \"$key\" ] || continue\n")
		b.WriteString("    export \"$key=$val\" 2>/dev/null || true\n")
		b.WriteString("  done < \"$f\"\n")
		b.WriteString("}\n")
		fmt.Fprintf(&b, "load_env_file %s\n", quote(sysEnvPath))
		if userEnvPath != sysEnvPath {
			fmt.Fprintf(&b, "load_env_file %s\n", quote(userEnvPath))
		}
		b.WriteString("echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: exported env from ~/.ollama/env + /etc/ollama/env (reload_env)\" >> \"$LOG\" 2>/dev/null || true\n")
	}
	// Real wake time, canonical format.
	b.WriteString("WAKE=$(date '+%Y-%m-%d %H:%M:%S')\n")
	b.WriteString("PROMPT=\"$FALLBACK_PROMPT\"\n")
	b.WriteString("if command -v python3 >/dev/null 2>&1; then\n")
	b.WriteString("  P=$(python3 - \"$SNAP\" \"$WAKE\" <<'PYEOF'\n")
	b.WriteString("import json, sys\n")
	b.WriteString("path, wake = sys.argv[1], sys.argv[2]\n")
	b.WriteString("try:\n")
	b.WriteString("    d = json.load(open(path))\n")
	b.WriteString("except Exception:\n")
	b.WriteString("    sys.exit(1)\n")
	b.WriteString("print('[hibernate wake ' + d['id'] + '] You were hibernated at ' + d['held_at'] + '. Woken at ' + wake + '. Scheduled wake was ' + d.get('wake_at', '') + '. Your wake note follows — continue the work it describes; you do not need to read any files.\\n\\n' + d['message'])\n")
	b.WriteString("PYEOF\n)\n")
	b.WriteString("  [ -n \"$P\" ] && PROMPT=\"$P\"\n")
	b.WriteString("fi\n")

	launchArgs := wakeLaunchArgs(exe)
	cmdline := launchArgs
	// tmux argv form: when new-session gets a SINGLE command string it runs it
	// through `sh -c` in the tmux server's environment, where the watcher's
	// EXE/MODEL/PROMPT variables do not exist → "tui: command not found" and
	// the pane dies instantly (the 2026-12-06 "second part never comes up" bug).
	// Passing separate argv makes tmux exec the binary directly: no shell, no
	// quoting, and the multi-line note survives verbatim.
	tmuxLine := "tmux new-session -d -s \"$SESSION\" -- " + launchArgs
	// Observability: the watcher's own progress goes to <id>.log in BOTH modes,
	// and tmux launch errors are captured there too. Without this a wake that
	// dies silently leaves no trace at all (the 2026-12-06 delay=1 test failure
	// was undiagnosable for exactly this reason). Logs are append-only; stale
	// ones are swept with snapshots/scripts by SweepStaleHibernateSnapshots.
	b.WriteString("echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: target reached, launching $MODEL (wake_in_tmux)\" >> \"$LOG\" 2>/dev/null || true\n")
	if snap.Tmux {
		b.WriteString("if command -v tmux >/dev/null 2>&1; then\n")
		b.WriteString("  if tmux has-session -t \"$SESSION\" 2>/dev/null; then\n")
		// The wait pane (countdown) exists since arming time: respawn it in
		// place so a user already attached sees the TUI appear there instead
		// of the session dying. argv form, same reason as tmuxLine.
		b.WriteString("    rm -f \"$WAITSCRIPT\"\n")
		b.WriteString("    echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: respawning pane in $SESSION with the TUI\" >> \"$LOG\" 2>/dev/null || true\n")
		b.WriteString("    tmux respawn-pane -k -t \"$SESSION\" -- " + launchArgs + " 2>>\"$LOG\" || {\n")
		b.WriteString("      echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: respawn-pane FAILED — recreating $SESSION\" >> \"$LOG\"\n")
		b.WriteString("      tmux kill-session -t \"$SESSION\" 2>>\"$LOG\"\n")
		b.WriteString("      sleep 1\n")
		b.WriteString("      " + tmuxLine + " 2>>\"$LOG\" || echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: tmux new-session FAILED for $SESSION (see above)\" >> \"$LOG\"\n")
		b.WriteString("    }\n")
		b.WriteString("  else\n")
		// No wait pane (tmux came up late or was killed): plain fresh launch.
		b.WriteString("    " + tmuxLine + " 2>>\"$LOG\" && echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: tmux session $SESSION started\" >> \"$LOG\" || echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: tmux new-session FAILED for $SESSION (see above)\" >> \"$LOG\"\n")
		b.WriteString("  fi\n")
		b.WriteString("else\n")
		b.WriteString("  echo \"[$(date '+%Y-%m-%d %H:%M:%S')] watcher: tmux not found — background fallback launch\" >> \"$LOG\" 2>/dev/null || true\n")
		b.WriteString("  " + cmdline + " >> \"$LOG\" 2>&1 &\n")
		b.WriteString("fi\n")
	} else {
		b.WriteString(cmdline + " >> \"$LOG\" 2>&1 &\n")
	}
	b.WriteString("rm -f \"$SCRIPT\"\n")

	return b.String(), nil
}

// writeWatcherScriptOnly materialises a watcher script WITHOUT starting it.
// Test helper: lets unit tests assert on the generated script while guaranteeing
// no detached process outlives the test run (the real one sleeps for wake_after_minutes).
func writeWatcherScriptOnly(dir string, snap hibernateSnapshot, _ string) error {
	script := filepath.Join(dir, snap.scriptName())
	content, err := renderHibernateWatcherScript(snap)
	if err != nil {
		return err
	}
	return os.WriteFile(script, []byte(content), 0o755)
}

// writeWatcherScriptAndStart writes the script and launches it detached (setsid),
// so it survives the TUI quitting microseconds later.
func writeWatcherScriptAndStart(script, content, workDir string) error {
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		return err
	}
	cmd := exec.Command("/bin/bash", script)
	if workDir != "" {
		cmd.Dir = workDir
	}
	if runtime.GOOS != "windows" {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Detach fully: the watcher must not be reaped with the TUI's process group.
	_ = cmd.Process.Release()
	return nil
}

// HibernateTmuxSessionName is the visible tmux session a hibernated model
// wakes in: hibernate-<YYYYMMDD-HHMMSS-µs>, unique per sleep so several
// agents can hibernate at once without colliding.
func HibernateTmuxSessionName(id string) string { return "hibernate-" + id }

// SweepStaleHibernateSnapshots removes snapshots, watcher scripts and logs
// older than hibernateTTL. Called at TUI startup and by the tool itself so
// files never pile up. Returns the number of removed files.
func SweepStaleHibernateSnapshots(dir string, now time.Time) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	cutoff := now.Add(-hibernateTTL)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".sh") && !strings.HasSuffix(name, ".log") {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, name)); err == nil {
			removed++
		}
	}
	return removed
}

func sweepStaleHibernateSnapshots(dir string, now time.Time) {
	SweepStaleHibernateSnapshots(dir, now)
}

// HibernateSnapshotView is the exported, minimal view of a sleep snapshot
// used by callers (TUI) that need to rebuild the wake prompt from a snapshot
// file without touching the internal struct.
type HibernateSnapshotView struct {
	ID        string
	Model     string
	Message   string
	HeldAt    time.Time
	WakeAt    time.Time
	Tmux      bool
	ReloadEnv bool
}

// SnapshotFromView converts the exported view back to the internal snapshot.
func SnapshotFromView(v HibernateSnapshotView) hibernateSnapshot {
	return hibernateSnapshot{
		ID:        v.ID,
		Model:     v.Model,
		Message:   v.Message,
		HeldAt:    v.HeldAt,
		WakeAt:    v.WakeAt,
		Tmux:      v.Tmux,
		ReloadEnv: v.ReloadEnv,
	}
}

// ViewFromSnapshot converts the internal snapshot to the exported view.
func ViewFromSnapshot(s hibernateSnapshot) HibernateSnapshotView {
	return HibernateSnapshotView{
		ID:        s.ID,
		Model:     s.Model,
		Message:   s.Message,
		HeldAt:    s.HeldAt,
		WakeAt:    s.WakeAt,
		Tmux:      s.Tmux,
		ReloadEnv: s.ReloadEnv,
	}
}

// HibernateSnapshotFromFile reads and decodes the snapshot <id>.json from the
// hibernate directory. Used by the TUI wake consumption path.
func HibernateSnapshotFromFile(id string) (hibernateSnapshot, error) {
	var s hibernateSnapshot
	path := filepath.Join(HibernateDir(), id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	return s, nil
}

// ValidHibernateID reports whether id is a well-formed sleep id
// (YYYYMMDD-HHMMSS-microseconds). Used by tests and the TUI.
func ValidHibernateID(id string) bool {
	return hibernateIDPattern.MatchString(id)
}
