package tools

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/ollama/ollama/agent"
	knowledge "github.com/ollama/ollama/internal/knowledge"
)

// withHome points HOME at a temp dir so knowledge.Dir() lands there.
func withHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return filepath.Join(home, ".ollama", "knowledge")
}

func runKnowledgeSearch(t *testing.T, query string) string {
	t.Helper()
	res, err := (KnowledgeSearch{}).Execute(context.Background(), agent.ToolContext{}, map[string]any{"query": query})
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	return res.Content
}

// requireFTS5Tools skips the test if FTS5 is not available in this SQLite
// build (i.e. tests run without `-tags fts5`).
func requireFTS5Tools(t *testing.T) {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Skipf("cannot open sqlite: %v", err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE VIRTUAL TABLE t USING fts5(x)`)
	if err != nil {
		t.Skipf("FTS5 not available in this SQLite build (run with -tags fts5): %v", err)
	}
}

func TestKnowledgeSearchEmptyBase(t *testing.T) {
	dir := withHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := runKnowledgeSearch(t, "anything")
	if !strings.Contains(out, "empty") {
		t.Fatalf("want empty-base message, got: %s", out)
	}
}

func TestKnowledgeSearchFindsContentAndReindexes(t *testing.T) {
	requireFTS5Tools(t)
	dir := withHome(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeKBFile(t, filepath.Join(dir, "notes.md"), "# Ollama notes\n\nOllama runs local models through a simple HTTP API.\n")

	out := runKnowledgeSearch(t, "local model runner http api")
	if !strings.Contains(out, "notes.md") || !strings.Contains(out, "HTTP API") {
		t.Fatalf("want notes.md hit with content, got: %s", out)
	}

	// New output format must give the agent an absolute path plus a 1-based
	// line range so it can fetch more directly with the read tool, and surface
	// the file's update date so the model can judge staleness.
	abs := filepath.Join(dir, "notes.md")
	if !strings.Contains(out, abs) {
		t.Fatalf("want absolute source path %q in output, got:\n%s", abs, out)
	}
	if !strings.Contains(out, "(lines ") || !strings.Contains(out, "updated ") {
		t.Fatalf("want 'lines N-M' range marker and update date in output, got:\n%s", out)
	}

	// New file appears on disk: next search must transparently reindex and find it.
	writeKBFile(t, filepath.Join(dir, "weather.txt"), "The weather in Voronezh is rainy.\n")
	out = runKnowledgeSearch(t, "voronezh rain")
	if !strings.Contains(out, "weather.txt") {
		t.Fatalf("want weather.txt hit after lazy reindex, got: %s", out)
	}
}

func TestKnowledgeSearchNoMatch(t *testing.T) {
	requireFTS5Tools(t)
	dir := withHome(t)
	writeKBFile(t, filepath.Join(dir, "a.md"), "# one\n\ntext here\n")
	out := runKnowledgeSearch(t, "zzzqqq xxx")
	if !strings.Contains(out, "No relevant results") {
		t.Fatalf("want no-match message, got: %s", out)
	}
}

func TestKnowledgeSearchEmptyQuery(t *testing.T) {
	withHome(t)
	out := runKnowledgeSearch(t, "   ")
	if !strings.Contains(out, "empty") || !strings.Contains(strings.ToLower(out), "error") {
		t.Fatalf("want empty-query error, got: %s", out)
	}
}

func TestResolveMaxResultsClampAndDefault(t *testing.T) {
	cases := []struct { name string; args map[string]any; want int }{
		{"missing uses default 6", map[string]any{}, knowledge.DefaultMaxChunks},
		{"nil uses default", nil, knowledge.DefaultMaxChunks},
		{"garbage uses default", map[string]any{"max_results": "ten"}, knowledge.DefaultMaxChunks},
		{"zero clamps to default", map[string]any{"max_results": float64(0)}, knowledge.DefaultMaxChunks},
		{"negative clamps to default", map[string]any{"max_results": -5.0}, knowledge.DefaultMaxChunks},
		{"explicit passes through", map[string]any{"max_results": 12.0}, 12},
		{"int variant passes", map[string]any{"max_results": 4}, 4},
		{"above ceiling clamps to limit", map[string]any{"max_results": 999.0}, knowledge.MaxSearchLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := resolveMaxResults(c.args); got != c.want {
				t.Fatalf("resolveMaxResults(%v) = %d, want %d", c.args, got, c.want)
			}
		})
	}
}

func TestKnowledgeSearchDefaultHeaderShowsSix(t *testing.T) {
	requireFTS5Tools(t)
	dir := withHome(t)
	writeKBFile(t, filepath.Join(dir, "notes.md"), "# notes\n\nOllama runs local models through a simple HTTP API.\n")
	out := runKnowledgeSearch(t, "local model runner http api")
	if !strings.Contains(out, "max_results=6") {
		t.Fatalf("default search should report max_results=%d, got:\n%s", knowledge.DefaultMaxChunks, out)
	}
}

func writeKBFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}
