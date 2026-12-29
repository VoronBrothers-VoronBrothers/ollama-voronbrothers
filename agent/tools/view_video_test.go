package tools

import (
	"os"
	"testing"

	"github.com/ollama/ollama/agent"
)

func TestViewVideoLoadsExistingFile(t *testing.T) {
	// MP4 header: 12-byte box + "ftyp" at offset 4 (minimal valid magic).
	data := []byte{0, 0, 0, 24, 'f', 't', 'y', 'p', 'i', 's', 'o', 'm'}
	f, err := os.CreateTemp(t.TempDir(), "clip-*.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatal(err)
	}
	f.Close()

	v := &ViewVideo{}
	res, err := v.Execute(t.Context(), agent.ToolContext{}, map[string]any{"path": f.Name()})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if len(res.Videos) != 1 || len(res.Videos[0]) != len(data) {
		t.Fatalf("expected 1 video attachment, got %d", len(res.Videos))
	}
	if res.Content == "" {
		t.Fatal("expected non-empty content")
	}
}
