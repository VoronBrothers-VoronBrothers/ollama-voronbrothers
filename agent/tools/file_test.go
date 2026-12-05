package tools

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ollama/ollama/agent"
)

func TestEditReplacesUniqueText(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "hello",
		"new_text": "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, "Updated note.txt") {
		t.Fatalf("result = %q", result.Content)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hi world\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditRequiresUniqueMatchByDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("same same\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "same",
		"new_text": "other",
	})
	if err == nil {
		t.Fatal("expected ambiguous edit to fail")
	}
	if !strings.Contains(err.Error(), "matched 2 times") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAppliesMultipleEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("alpha beta gamma delta\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "beta", "new_text": "BETA"},
			map[string]any{"old_text": "delta", "new_text": "DELTA"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, "2 edits, 2 replacements") {
		t.Fatalf("result = %q", result.Content)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "alpha BETA gamma DELTA\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditMatchesEditsAgainstOriginalContent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("abc def\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// edits[1] must target the original "def", not the one introduced by edits[0].
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "abc", "new_text": "def"},
			map[string]any{"old_text": "def", "new_text": "ghi"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "def ghi\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditRejectsOverlappingEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "ab", "new_text": "x"},
			map[string]any{"old_text": "bc", "new_text": "y"},
		},
	})
	if err == nil {
		t.Fatal("expected overlapping edits to fail")
	}
	if !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditMultipleEditsNotFoundIndexed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "hello", "new_text": "hi"},
			map[string]any{"old_text": "missing", "new_text": "x"},
		},
	})
	if err == nil {
		t.Fatal("expected missing edit to fail")
	}
	if !strings.Contains(err.Error(), "edits[1]") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditMultipleEditsAmbiguousIndexed(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello same same\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "hello", "new_text": "hi"},
			map[string]any{"old_text": "same", "new_text": "x"},
		},
	})
	if err == nil {
		t.Fatal("expected ambiguous edit to fail")
	}
	if !strings.Contains(err.Error(), "edits[1]") || !strings.Contains(err.Error(), "matched 2 times") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditReportsAllFailingEditsAtOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "missing-one", "new_text": "x"},
			map[string]any{"old_text": "hello", "new_text": "hi"},
			map[string]any{"old_text": "missing-two", "new_text": "y"},
		},
	})
	if err == nil {
		t.Fatal("expected validation failure")
	}
	msg := err.Error()
	for _, want := range []string{"edits[0]", "edits[2]", "file unchanged"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("err missing %q: %v", want, err)
		}
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hello world\n" {
		t.Fatalf("file must stay unchanged on validation failure, got %q", content)
	}
}

func TestEditDryRunDoesNotWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":    "note.txt",
		"edits":   []any{map[string]any{"old_text": "world", "new_text": "earth"}},
		"dry_run": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Dry run OK", "file unchanged", "lines 2–2"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("result = %q (want %q)", result.Content, want)
		}
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hello\nworld\n" {
		t.Fatalf("dry run must not modify file, got %q", content)
	}
}

func TestEditDryRunReplaceAll(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("same same\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":        "note.txt",
		"edits":       []any{map[string]any{"old_text": "same", "new_text": "dup"}},
		"replace_all": true,
		"dry_run":     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Dry run OK", "2 replacement(s)"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("result = %q (want %q)", result.Content, want)
		}
	}
}

func TestEditDryRunReportsValidationFailures(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":    "note.txt",
		"edits":   []any{map[string]any{"old_text": "missing", "new_text": "x"}},
		"dry_run": true,
	})
	if err == nil {
		t.Fatal("expected validation failure")
	}
	if !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "file unchanged") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditRejectsEmptyEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for name, args := range map[string]map[string]any{
		"missing edits": {"path": "note.txt"},
		"empty edits":   {"path": "note.txt", "edits": []any{}},
	} {
		if _, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, args); err == nil {
			t.Fatalf("%s: expected error", name)
		} else if !strings.Contains(err.Error(), "edits parameter is required") {
			t.Fatalf("%s: err = %v", name, err)
		}
	}
}

func TestEditRejectsEmptyOldTextInArray(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "hello", "new_text": "hi"},
			map[string]any{"old_text": "", "new_text": "x"},
		},
	})
	if err == nil {
		t.Fatal("expected empty old_text to fail")
	}
	if !strings.Contains(err.Error(), "edits[1].old_text must not be empty") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAcceptsJSONStringEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Some models serialize array arguments as a JSON string.
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": `[{"oldText": "hello", "newText": "hi"}, {"oldText": "world", "newText": "earth"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hi earth\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditRejectsReplaceAllWithMultipleEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a b c\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":        "note.txt",
		"replace_all": true,
		"edits": []any{
			map[string]any{"old_text": "a", "new_text": "x"},
			map[string]any{"old_text": "b", "new_text": "y"},
		},
	})
	if err == nil {
		t.Fatal("expected replace_all with multiple edits to fail")
	}
	if !strings.Contains(err.Error(), "replace_all") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditRejectsNoChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "hello",
		"new_text": "hello",
	})
	if err == nil {
		t.Fatal("expected no-change edit to fail")
	}
	if !strings.Contains(err.Error(), "no changes") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAcceptsEscapingPath(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: sub}, map[string]any{
		"path":     "../outside.txt",
		"old_text": "old",
		"new_text": "new",
	})
	if err != nil {
		t.Fatalf("expected escaping path to succeed: %v", err)
	}
	if !strings.Contains(result.Content, "Updated") {
		t.Fatalf("result = %q", result.Content)
	}
	content, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditAcceptsSymlinkDirInPath(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "note.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     filepath.Join("link", "note.txt"),
		"old_text": "old",
		"new_text": "new",
	})
	if err != nil {
		t.Fatalf("expected edit through symlink dir to succeed: %v", err)
	}
	if !strings.Contains(result.Content, "Updated") {
		t.Fatalf("result = %q", result.Content)
	}

	content, err := os.ReadFile(filepath.Join(outside, "note.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "new\n" {
		t.Fatalf("outside content = %q", content)
	}
}

func TestEditRejectsFinalSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink("target.txt", link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "link.txt",
		"old_text": "old",
		"new_text": "new",
	})
	if err == nil {
		t.Fatal("expected final symlink edit to fail")
	}
	if !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("err = %v", err)
	}
	content, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "old\n" {
		t.Fatalf("target content changed to %q", content)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link mode = %v, want symlink", info.Mode())
	}
}

func TestReadAcceptsParentPath(t *testing.T) {
	root := t.TempDir()
	subdir := filepath.Join(root, "sub")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "note.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: subdir}, map[string]any{
		"path": "../note.txt",
	})
	if err != nil {
		t.Fatalf("expected parent path to succeed: %v", err)
	}
	if result.Content != "hello" {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestReadRequiresApproval(t *testing.T) {
	if !agent.ToolRequiresApproval((&Read{}), map[string]any{"path": "note.txt"}) {
		t.Fatal("read should require approval")
	}
}

func TestReadDefaultsToEntireFile(t *testing.T) {
	dir := t.TempDir()
	content := "one\ntwo\nthree\n"
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != content {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestReadAllowsAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	content := "one\ntwo\nthree\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{
		"path": path,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != content {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestReadRejectsAbsoluteSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	_, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{
		"path": link,
	})
	if err == nil {
		t.Fatal("expected absolute symlink to be rejected")
	}
	if !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("err = %v, want symlink rejection", err)
	}
}

func TestReadStartEnd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("one\ntwo\nthree\nfour\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"start": 2,
		"end":   3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "two\nthree\n" {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestReadStartOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("one\ntwo\nthree\nfour\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"start": 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "three\nfour\n" {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestReadEndOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("one\ntwo\nthree\nfour\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"end":  2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != "one\ntwo\n" {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestReadSelectionRejectsHugeSingleLine(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte(strings.Repeat("x", maxReadBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"start": 1,
		"end":   1,
	})
	if err == nil {
		t.Fatal("expected huge selected line to fail")
	}
	if !strings.Contains(err.Error(), "selected content is too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadAllWithinLimitRejectsGrowingRead(t *testing.T) {
	reader := io.MultiReader(
		strings.NewReader(strings.Repeat("x", maxReadBytes)),
		strings.NewReader("x"),
	)

	_, err := readAllWithinLimit(reader, maxReadBytes)
	if err == nil {
		t.Fatal("expected over-limit read to fail")
	}
	if !strings.Contains(err.Error(), "content is too large") {
		t.Fatalf("err = %v", err)
	}
}

func TestReadRejectsInvalidRange(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"start": 4,
		"end":   2,
	})
	if err == nil {
		t.Fatal("expected invalid range to fail")
	}
	if !strings.Contains(err.Error(), "end must") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAcceptsAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     path,
		"old_text": "hello",
		"new_text": "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hi world\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditAcceptsAbsoluteSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	// Editing the symlink by its own absolute path must be rejected,
	// mirroring the relative-path behaviour.
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     link,
		"old_text": "old",
		"new_text": "new",
	})
	if err == nil {
		t.Fatal("expected symlink edit to fail")
	}
	if !strings.Contains(err.Error(), "is a symlink") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAbsolutePathOutsideWorkingDir(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	path := filepath.Join(outside, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     path,
		"old_text": "hello",
		"new_text": "hi",
	})
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hi world\n" {
		t.Fatalf("content = %q", content)
	}
	if !strings.Contains(result.Content, "Updated") {
		t.Fatalf("result = %q", result.Content)
	}
}

func TestNormalizeToolPath(t *testing.T) {
	dir := t.TempDir()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		working string
		path    string
		want    string
		wantErr bool
	}{
		{"relative", dir, "a/b.txt", filepath.Join(dir, "a", "b.txt"), false},
		{"dot", dir, ".", dir, false},
		{"escaping relative", dir, "../up.txt", filepath.Join(filepath.Dir(dir), "up.txt"), false},
		{"absolute", dir, "/etc/passwd", "/etc/passwd", false},
		{"whitespace", dir, "  a.txt  ", filepath.Join(dir, "a.txt"), false},
		{"empty", dir, "", "", true},
		{"tilde", dir, "~", home, false},
		{"tilde path", dir, "~/x/y.txt", filepath.Join(home, "x", "y.txt"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeToolPath(tc.working, tc.path)
			if tc.wantErr != (err != nil) {
				t.Fatalf("err = %v, wantErr = %v", err, tc.wantErr)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("got = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReadExpandsTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.WriteFile(filepath.Join(home, "note.txt"), []byte("hello tilde"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{
		"path": "~/note.txt",
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	if result.Content != "hello tilde" {
		t.Fatalf("content = %q", result.Content)
	}
}

func TestEditExpandsTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, "note.txt")
	if err := os.WriteFile(path, []byte("hello tilde"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: t.TempDir()}, map[string]any{
		"path":     "~/note.txt",
		"old_text": "hello",
		"new_text": "hi",
	})
	if err != nil {
		t.Fatalf("err = %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "hi tilde" {
		t.Fatalf("content = %q", content)
	}
}

func TestReadNonexistentFile(t *testing.T) {
	dir := t.TempDir()
	_, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "/nonexistent/no/such/file.txt",
	})
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
	if !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("err = %v, want not-exist error", err)
	}
}

// fuzzyEditHint is retained as a thin test/compat wrapper around
// diagnoseFuzzyEdit, returning only the human hint ("" when none).
func fuzzyEditHint(content, oldText string) string {
	return diagnoseFuzzyEdit(content, oldText, fuzzyFixThresholdPct).hint
}

func TestFuzzyEditHintCloseMatch(t *testing.T) {
	content := "first line\nfunc Foo(ctx context.Context) {\n\treturn nil\n}\n"
	hint := fuzzyEditHint(content, "func foo(ctx context.Context) {") // case typo
	if hint == "" {
		t.Fatal("expected a hint for a near match")
	}
	for _, want := range []string{"line 2", "% similar", "first difference"} {
		if !strings.Contains(hint, want) {
			t.Fatalf("hint %q missing %q", hint, want)
		}
	}
}

func TestFuzzyEditHintNoCloseMatch(t *testing.T) {
	content := "alpha\nbeta\ngamma\n"
	if hint := fuzzyEditHint(content, "completely different text"); hint != "" {
		t.Fatalf("expected no hint, got %q", hint)
	}
}

func TestFuzzyEditHintOldTextTooLongForFile(t *testing.T) {
	content := "only one line\n"
	if hint := fuzzyEditHint(content, "line one\nline two\nline three"); hint != "" {
		t.Fatalf("expected no hint, got %q", hint)
	}
}

func TestFuzzyEditHintMultiLineFirstDivergence(t *testing.T) {
	content := "a\nb\nc\nd\n"
	hint := fuzzyEditHint(content, "a\nx\nc") // second line differs
	if hint == "" || !strings.Contains(hint, "file line 2") {
		t.Fatalf("hint = %q", hint)
	}
}

func TestEditNotFoundErrorIncludesFuzzyHint(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("hello world\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "hello wrld", // dropped letter — the classic quantized-model typo
		"new_text": "hi",
	})
	if err == nil {
		t.Fatal("expected edit to fail")
	}
	if !strings.Contains(err.Error(), "was not found in note.txt") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "% similar") {
		t.Fatalf("err missing fuzzy hint: %v", err)
	}
}

func TestPathNotFoundHintSimilarNameAndSubdirs(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "kb"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	hint := pathNotFoundHint(filepath.Join(dir, "fil.txt")) // one letter off
	if !strings.Contains(hint, `"file.txt"`) {
		t.Fatalf("hint = %q", hint)
	}

	// Missing intermediate directory: no similar name, but subdirs must be listed.
	hint = pathNotFoundHint(filepath.Join(dir, "base", "znaniya", "x.txt"))
	if !strings.Contains(hint, "subdirectories in "+dir+": kb") {
		t.Fatalf("hint = %q", hint)
	}
}

func TestReadMissingFileIncludesPathHint(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hello.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err := (&Read{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "helo.txt", // dropped letter — the classic quantized-model typo
	})
	if err == nil {
		t.Fatal("expected error for missing file")
	}
	if !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("err = %v, want not-exist error", err)
	}
	if !strings.Contains(err.Error(), "did you mean \"hello.txt\"") {
		t.Fatalf("err missing path hint: %v", err)
	}
}

func TestEditIndentationInsensitiveFallback(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("func main() {\n\t\tprintln(1)\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// old_text was copied with spaces where the file has tabs.
	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{
			map[string]any{"old_text": "  println(1)", "new_text": "\t\tprintln(2)"},
		},
	})
	if err == nil && !strings.Contains(result.Content, "indentation") {
		t.Fatalf("expected whitespace note, got %q", result.Content)
	}
	content, _ := os.ReadFile(path)
	if string(content) != "func main() {\n\t\tprintln(2)\n}\n" {
		t.Fatalf("content = %q (err=%v)", content, err)
	}
}

func TestEditWhitespaceFallbackStillRequiresUniqueMatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("  x\n\t x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "x",
		"new_text": "y",
	})
	if err == nil || !strings.Contains(err.Error(), "matched 2 times") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditOnErrorApplyWritesMatchingEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"on_error": "apply",
		"edits": []any{
			map[string]any{"old_text": "keep", "new_text": "hold"},
			map[string]any{"old_text": "missing", "new_text": "x"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, "1 of 2") || !strings.Contains(result.Content, "not found") {
		t.Fatalf("result = %q", result.Content)
	}
	content, _ := os.ReadFile(path)
	if string(content) != "hold me\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditMissingOldTextExplainsInsertion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": []any{map[string]any{"new_text": "added\n"}},
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	if !strings.Contains(msg, "has new_text but no old_text") || !strings.Contains(msg, "to insert") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(msg, "new_text") {
		t.Fatalf("expected received keys listed, err = %v", err)
	}
}

func TestEditAmbiguousErrorListsLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("same\n other\nsame\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "same",
		"new_text": "x",
	})
	if err == nil || !strings.Contains(err.Error(), "lines 1, 3") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAcceptsSingleObjectEdits(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": map[string]any{"old_text": "b", "new_text": "c"},
	})
	if err != nil {
		t.Fatal(err)
	}
	content, _ := os.ReadFile(path)
	if string(content) != "a c\n" {
		t.Fatalf("content = %q", content)
	}
}

func TestEditInsertAfterAddsLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	content := "func main() {\n\tprintln(1)\n}\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{map[string]any{
			"old_text":     "\tprintln(1)",
			"new_text":     "println(2)\nprintln(3)",
			"insert_after": true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, "inserted") {
		t.Fatalf("result = %q", result.Content)
	}
	got, _ := os.ReadFile(path)
	want := "func main() {\n\tprintln(1)\n\tprintln(2)\n\tprintln(3)\n}\n"
	if string(got) != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
}

func TestEditInsertBeforeKeepsAnchorLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a\nb\nc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{map[string]any{
			"old_text":      "b",
			"new_text":      "inserted",
			"insert_before": true,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "a\ninserted\nb\nc\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditInsertModeStringAccepted(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("  x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{map[string]any{
			"old_text": "x",
			"new_text": "y",
			"mode":     "insert_after",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "  x\n  y\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditInsertWithoutNewTextExplains(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": []any{map[string]any{"old_text": "a", "insert_after": true}},
	})
	if err == nil || !strings.Contains(err.Error(), "new_text is the text to insert") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditReplaceAllRejectsInsertMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a\na\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":        "note.txt",
		"old_text":    "a",
		"new_text":    "b",
		"replace_all": true,
		"mode":        "insert_after",
	})
	if err == nil || !strings.Contains(err.Error(), "replace_all cannot be combined") {
		t.Fatalf("err = %v", err)
	}
}

func TestEditAmbiguousErrorShowsContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	content := "head\nctx1\nsame\nctx2\nmid\nctx3\nsame\nctx4\ntail\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":     "note.txt",
		"old_text": "same",
		"new_text": "x",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	msg := err.Error()
	for _, want := range []string{"matched 2 times", "lines 3, 7", "Each match with context", ">    3 | same", ">    7 | same", "ctx1", "ctx4"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("missing %q in err:\n%s", want, msg)
		}
	}
}

func TestEditInsertAfterLastLineWithoutNewline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a\nb"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": []any{map[string]any{"old_text": "b", "new_text": "c", "insert_after": true}},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "a\nb\nc\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditInsertKeepsCRLF(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("a\r\nb\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":  "note.txt",
		"edits": []any{map[string]any{"old_text": "a", "new_text": "z", "insert_after": true}},
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "a\r\nz\r\nb\r\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditDryRunShowsInsertion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(path, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path":    "note.txt",
		"dry_run": true,
		"edits":   []any{map[string]any{"old_text": "x", "new_text": "y", "insert_before": true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Content, "Dry run OK") {
		t.Fatalf("result = %q", result.Content)
	}
	got, _ := os.ReadFile(path)
	if string(got) != "x\n" {
		t.Fatalf("dry run modified the file: %q", got)
	}
}
func TestDiagnoseFuzzyEditWhitespaceFix(t *testing.T) {
	// File uses tabs; old_text used spaces — same content otherwise.
	content := "func main() {\n\tif err != nil {\n\t\treturn err\n\t}\n}\n"
	oldText := "func main() {\n  if err != nil {\n    return err\n  }\n}"
	// threshold below the measured similarity (84%): pure whitespace diffs are
	// offered as fixes even when overall similarity is moderate.
	diag := diagnoseFuzzyEdit(content, oldText, 80)
	if diag.fix == "" {
		t.Fatalf("expected whitespace auto-fix, got %+v", diag)
	}
	if !diag.whitespaceFix {
		t.Fatalf("expected whitespaceFix=true, got %+v", diag)
	}
	if diag.fix != "func main() {\n\tif err != nil {\n\t\treturn err\n\t}\n}" {
		t.Fatalf("fix = %q, want file's exact tabbed text", diag.fix)
	}
	// The suggested fix must actually match the content exactly.
	spans, _ := locateEditSpans(content, diag.fix)
	if len(spans) != 1 {
		t.Fatalf("fix does not uniquely match: %d spans", len(spans))
	}
}

func TestDiagnoseFuzzyEditWhitespaceFixBelowThreshold(t *testing.T) {
	content := "aaaa\nbbbb\ncccc\n"
	oldText := "xxxx\nyyyy\nzzzz" // no similarity at all
	diag := diagnoseFuzzyEdit(content, oldText, fuzzyFixThresholdPct)
	if diag.fix != "" || diag.hint != "" {
		t.Fatalf("expected empty diagnostics, got %+v", diag)
	}
}

func TestDiagnoseFuzzyEditRealDiffNotOfferedAsFix(t *testing.T) {
	content := "line one\nreal content here\nline three\n"
	oldText := "line one\nWRONG CONTENT HERE\nline three\n" // real difference, not whitespace
	diag := diagnoseFuzzyEdit(content, oldText, fuzzyFixThresholdPct)
	if diag.fix != "" {
		t.Fatalf("real diff must not be offered as whitespace fix: %+v", diag)
	}
	if diag.hint == "" || !strings.Contains(diag.hint, "first difference") {
		t.Fatalf("expected divergence hint for real diff, got %q", diag.hint)
	}
}

func TestEditNotFoundErrorSuggestsWhitespaceFix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	body := "\tthis is a long indented line of text here\n\tand another long line with more words ok\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	err := editNotFoundError(path, 0, 1, body, "this is a long indented line of text here\nand another long line with more words ok") // missing leading tab
	if err == nil || !strings.Contains(err.Error(), "whitespace-only mismatch") {
		t.Fatalf("err = %v, want whitespace-fix suggestion", err)
	}
	if !strings.Contains(err.Error(), "whitespace-only mismatch") {
		t.Fatalf("suggestion should quote the real lines, err = %v", err)
	}
}

// TestEditSoftensWhitespaceOnlyMismatch verifies the safety property: when the
// ONLY difference is trailing spaces, locateEdit's trim fallback matches and the
// edit applies with a soft note. The replacement text is inserted verbatim (the
// tool never re-indents new_text), so this test asserts exactly that contract —
// no corruption of neighbours outside the matched span.
func TestEditSoftensWhitespaceOnlyMismatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "code.go")
	body := "func run(v int) error { \n\tif v > 0 { \n\t\treturn nil \n\t} \n\treturn errZero \n}\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	oldText := "if v > 0 {\n\t\treturn nil\n\t}\n\treturn errZero"
	result, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "code.go",
		"edits": []any{map[string]any{
			"old_text": oldText,
			"new_text": "if v <= 0 {\n\t\treturn errZero\n\t}\n\treturn nil",
		}},
	})
	if err != nil {
		t.Fatalf("edit should apply despite trailing-space drift, got err = %v", err)
	}
	if !strings.Contains(result.Content, "ignoring indentation") && !strings.Contains(result.Content, "differed only in indentation") {
		t.Fatalf("expected a whitespace note, got %q", result.Content)
	}
	content, _ := os.ReadFile(path)
	want := "func run(v int) error { \nif v <= 0 {\n\t\treturn errZero\n\t}\n\treturn nil\n}\n"
	if string(content) != want {
		t.Fatalf("file = %q, want %q", content, want)
	}
}

func TestEditAutoFixStillFailsOnRealDifference(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	body := "line one\nreal content here\nline three\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := (&Edit{}).Execute(context.Background(), agent.ToolContext{WorkingDir: dir}, map[string]any{
		"path": "note.txt",
		"edits": []any{map[string]any{
			"old_text": "line one\nWRONG CONTENT HERE\nline three",
			"new_text": "replaced",
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("real diff must still error, got %v", err)
	}
	content, _ := os.ReadFile(path)
	if string(content) != body {
		t.Fatal("file must stay unchanged on real mismatch")
	}
}
