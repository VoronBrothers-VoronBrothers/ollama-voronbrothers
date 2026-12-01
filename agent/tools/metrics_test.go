package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ollama/ollama/agent"
)

// metricsRecorder points the tool metrics log at a temp file for one test and
// returns a reader for the records written so far.
func metricsRecorder(t *testing.T) func() []toolMetric {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tools.jsonl")
	t.Setenv("OLLAMA_TOOL_METRICS_FILE", path)
	t.Setenv("OLLAMA_TOOL_METRICS", "1")
	metricsOnce = false
	metricsOff = false
	metricsPath = ""
	t.Cleanup(func() {
		metricsOnce = false
		metricsOff = false
		metricsPath = ""
	})
	return func() []toolMetric {
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		var recs []toolMetric
		scanner := bufio.NewScanner(f)
		for scanner.Scan() {
			var rec toolMetric
			if err := json.Unmarshal(scanner.Bytes(), &rec); err != nil {
				t.Fatalf("bad metric line %q: %v", scanner.Text(), err)
			}
			recs = append(recs, rec)
		}
		return recs
	}
}

func TestEditMetricsRecordsMissingOldText(t *testing.T) {
	read := metricsRecorder(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	os.WriteFile(path, []byte("a\n"), 0o644)

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir, Model: "test/model"}, map[string]any{
		"path":  "note.txt",
		"edits": []any{map[string]any{"new_text": "b"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if code := errorCode(err); code != editCodeMissingOldText {
		t.Fatalf("code = %q", code)
	}
	recs := read()
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	rec := recs[0]
	if rec.Tool != "edit" || rec.Outcome != "error" || rec.Code != editCodeMissingOldText || rec.Model != "test/model" || rec.Path != "note.txt" {
		t.Fatalf("record = %+v", rec)
	}
}

func TestEditMetricsRecordsSuccessWithInsert(t *testing.T) {
	read := metricsRecorder(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	os.WriteFile(path, []byte("a\n"), 0o644)

	if _, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": []any{map[string]any{"old_text": "a", "new_text": "b", "insert_after": true}},
	}); err != nil {
		t.Fatal(err)
	}
	recs := read()
	if len(recs) != 1 {
		t.Fatalf("records = %d", len(recs))
	}
	rec := recs[0]
	if rec.Outcome != "ok" || rec.Edits != 1 || rec.Applied != 1 || rec.Inserts != 1 || rec.Code != "" {
		t.Fatalf("record = %+v", rec)
	}
}

func TestEditMetricsRecordsAmbiguousAndWhitespaceFallback(t *testing.T) {
	read := metricsRecorder(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	os.WriteFile(path, []byte("same\nother\nsame\n"), 0o644)

	if _, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "same",
		"new_text": "x",
	}); err == nil {
		t.Fatal("expected ambiguous error")
	}

	// Indentation drift must be recorded as a successful softened match.
	os.WriteFile(path, []byte("func f() {\n\tprintln(1)\n}\n"), 0o644)
	if _, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "  println(1)\n",
		"new_text": "\tprintln(2)\n",
	}); err != nil {
		t.Fatal(err)
	}

	recs := read()
	if len(recs) != 2 {
		t.Fatalf("records = %d: %+v", len(recs), recs)
	}
	if recs[0].Code != editCodeAmbiguous || recs[0].Outcome != "error" {
		t.Fatalf("ambiguous record = %+v", recs[0])
	}
	if recs[1].Outcome != "ok" || !recs[1].Whitespace {
		t.Fatalf("whitespace record = %+v", recs[1])
	}
}
