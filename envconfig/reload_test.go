package envconfig

import (
	"os"
	"path/filepath"
	"testing"
)

// TestReloadRereadsEnvFiles pins the contract behind new_context tool refresh:
// Var/ToolEnabled cache ~/.ollama/env with sync.Once, so an edit made while the
// process runs is invisible until Reload() re-parses the files. Without Reload a
// toggle flipped mid-session (e.g. OLLAMA_AGENT_TOOL_HIBERNATE=0) would only take
// effect after restarting the TUI or rebuilding the binary — exactly what the user hit.
func TestReloadRereadsEnvFiles(t *testing.T) {
	userHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(userHome, ".ollama"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Cache is primed with "off": env files are parsed once (sync.Once), so later
	// writes to the file must NOT be visible until Reload().
	writeEnvFile(t, filepath.Join(userHome, ".ollama", "env"), map[string]string{
		"OLLAMA_AGENT_TOOL_HIBERNATE": "0",
	})
	t.Setenv("HOME", userHome)
	resetCacheForTest()

	if ToolEnabled("OLLAMA_AGENT_TOOL_HIBERNATE") {
		t.Fatalf("precondition: hibernate should be disabled by the initial env file")
	}

	// User flips the switch to on while the process is running.
	writeEnvFile(t, filepath.Join(userHome, ".ollama", "env"), map[string]string{
		"OLLAMA_AGENT_TOOL_HIBERNATE": "1",
	})
	if ToolEnabled("OLLAMA_AGENT_TOOL_HIBERNATE") {
		t.Fatalf("without Reload the stale cache must still report disabled")
	}

	Reload()
	if !ToolEnabled("OLLAMA_AGENT_TOOL_HIBERNATE") {
		t.Fatalf("after Reload hibernate should be enabled from the updated env file")
	}
	defer resetCacheForTest()
}