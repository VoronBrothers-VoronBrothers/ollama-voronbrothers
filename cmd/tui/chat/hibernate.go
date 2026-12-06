package chat

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	agenttools "github.com/ollama/ollama/agent/tools"
)

// consumeHibernateWake recognises the wake prompt the hibernate watcher puts
// in the relaunched session's initial prompt, parses the sleep snapshot it
// references, and deletes the snapshot so hibernate files never pile up.
// Returns nil when the prompt is not a hibernate wake.
//
// The watcher builds the prompt as:
//
//	[hibernate wake <id>] You were hibernated at ... Woken at ...
//	<blank line>
//	<wake note>
//
// and names the snapshot <id>.json in ~/.ollama/hibernate/.
func consumeHibernateWake(prompt string) *hibernateWake {
	const prefix = "[hibernate wake "
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, prefix) {
		return nil
	}
	rest := strings.TrimPrefix(trimmed, prefix)
	end := strings.IndexByte(rest, ']')
	if end < 0 {
		return nil
	}
	id := strings.TrimSpace(rest[:end])
	if !agenttools.ValidHibernateID(id) {
		return nil
	}
	path := filepath.Join(agenttools.HibernateDir(), id+".json")

	// Rebuild the canonical prompt from the snapshot when it is still around,
	// so the delivered note is exactly what the tool intended (and carries the
	// hibernation timestamp). If the snapshot is already gone (cancelled,
	// swept, or double-consumed) the prompt itself still carries the note.
	if snap, err := agenttools.HibernateSnapshotFromFile(id); err == nil && strings.TrimSpace(snap.Message) != "" {
		trimmed = agenttools.HibernateWakePrompt(agenttools.ViewFromSnapshot(snap), time.Now())
	}

	// Consume: the snapshot has done its job; hibernate files never pile up.
	_ = os.Remove(path)
	return &hibernateWake{ID: id, Prompt: trimmed}
}

type hibernateWake struct {
	ID     string
	Prompt string
}
