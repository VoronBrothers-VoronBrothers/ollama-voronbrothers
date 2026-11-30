package tools

import (
	"strings"
	"testing"
)

func TestRenderMatchesNoTruncation(t *testing.T) {
	matches := []rgMatch{
		{path: "a.go", lineNo: 1, text: "foo"},
		{path: "b.py", lineNo: 7, text: "bar"},
	}
	out := renderMatches(matches, defaultSearchLimit)
	if !strings.Contains(out, "Found 2 matches.") {
		t.Fatalf("out = %q", out)
	}
	for _, want := range []string{"a.go:1: foo", "b.py:7: bar"} {
		if !strings.Contains(out, want) {
			t.Fatalf("out missing %q:\n%s", want, out)
		}
	}
}

func TestRenderMatchesTruncation(t *testing.T) {
	matches := make([]rgMatch, 30)
	for i := range matches {
		matches[i] = rgMatch{path: "f.txt", lineNo: i + 1, text: "x"}
	}
	out := renderMatches(matches, defaultSearchLimit)
	if !strings.Contains(out, "+5 more") {
		t.Fatalf("expected truncation notice, got:\n%s", out)
	}
	if !strings.Contains(out, "showing first 25") {
		t.Fatalf("expected 'showing first 25', got:\n%s", out)
	}
	// 30-я строка не должна присутствовать.
	if strings.Contains(out, "f.txt:30:") {
		t.Fatalf("match beyond limit leaked into output:\n%s", out)
	}
}

func TestRenderMatchesEmpty(t *testing.T) {
	if out := renderMatches(nil, defaultSearchLimit); out != "No matches found." {
		t.Fatalf("out = %q", out)
	}
}

func TestRenderFileListTruncation(t *testing.T) {
	data := []byte("a.go\nb.go\nc.go\n")
	out := renderFileList(data, 2)
	if !strings.Contains(out, "… and more files (limited)") {
		t.Fatalf("out = %q", out)
	}
	if strings.Contains(out, "c.go\n") {
		t.Fatalf("file beyond limit leaked: %s", out)
	}
	if !strings.Contains(out, "b.go") {
		t.Fatalf("out missing b.go:\n%s", out)
	}
}
