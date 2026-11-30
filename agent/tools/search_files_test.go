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
	out := renderMatches(matches, defaultSearchLimit, 0)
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
	out := renderMatches(matches, defaultSearchLimit, 0)
	if !strings.Contains(out, "+5 more") {
		t.Fatalf("expected truncation notice, got:\n%s", out)
	}
	if !strings.Contains(out, "Showing matches 1–25 of 30") {
		t.Fatalf("expected range header, got:\n%s", out)
	}
	// 30-я строка не должна присутствовать.
	if strings.Contains(out, "f.txt:30:") {
		t.Fatalf("match beyond limit leaked into output:\n%s", out)
	}
}

func TestRenderMatchesOffsetPaging(t *testing.T) {
	matches := make([]rgMatch, 30)
	for i := range matches {
		matches[i] = rgMatch{path: "f.txt", lineNo: i + 1, text: "x"}
	}

	out := renderMatches(matches, 5, 25)
	if !strings.Contains(out, "Showing matches 26–30 of 30") {
		t.Fatalf("out = %q", out)
	}
	for i, want := range []string{"f.txt:26:", "f.txt:30:"} {
		_ = i
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "f.txt:25:") {
		t.Fatalf("match before offset leaked into output:\n%s", out)
	}

	if out = renderMatches(matches, 5, 30); !strings.Contains(out, "only 30 match(es) found in total") {
		t.Fatalf("expected beyond-total message, got: %q", out)
	}
}

func TestRenderMatchesEmpty(t *testing.T) {
	if out := renderMatches(nil, defaultSearchLimit, 0); out != "No matches found." {
		t.Fatalf("out = %q", out)
	}
}

func TestRenderFileListTruncation(t *testing.T) {
	data := []byte("a.go\nb.go\nc.go\n")
	out := renderFileList(data, 2, 0)
	if !strings.Contains(out, "a.go") || !strings.Contains(out, "b.go") {
		t.Fatalf("out missing files:\n%s", out)
	}
	if strings.Contains(out, "c.go") {
		t.Fatalf("file beyond limit leaked: %s", out)
	}
	if !strings.Contains(out, "+1 more file") {
		t.Fatalf("missing extra-files notice:\n%s", out)
	}
}

func TestRenderFileListOffset(t *testing.T) {
	data := []byte("a.go\nb.go\nc.go\n")
	out := renderFileList(data, 2, 1)
	if strings.Contains(out, "a.go") {
		t.Fatalf("file before offset leaked: %s", out)
	}
	for _, want := range []string{"b.go", "c.go"} {
		if !strings.Contains(out, want) {
			t.Fatalf("out missing %q:\n%s", want, out)
		}
	}
}
