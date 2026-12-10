package tools

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/ollama/ollama/envconfig"
)

// TestMain isolates the package from machine env files, exactly like
// agent.TestMain: HOME points at an empty temp dir AND system env-file dirs are
// replaced with an EMPTY one, so neither ~/.ollama/env nor /etc/ollama/env leak
// into t.Setenv-based assertions. Without this a real
// OLLAMA_AGENT_VIEW_IMAGE_MAX_DIM line on the machine silently overrode test
// values and view_image downscale tests failed (incident 2026-12-10).
func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "tools-test")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", tmp)
	envconfig.SetEnvFileDirsForTest(filepath.Join(tmp, "etc-empty")) // no system file
	code := m.Run()
	envconfig.ResetCacheForTest()
	os.RemoveAll(tmp)
	os.Exit(code)
}

var _ = filepath.Join
