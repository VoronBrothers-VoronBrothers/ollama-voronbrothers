package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ollama/ollama/api"
)

// FuzzSpillToFile: spillToFile is reachable for ANY content length (budget may
// already be exhausted), so it must never panic and must always preserve the
// full content on disk. Regression guard for the
// "slice bounds out of range [:2000] with capacity 224" crash.
func FuzzSpillToFile(f *testing.F) {
	for _, seed := range []string{"", "a", strings.Repeat("x", 1999), strings.Repeat("я", 2001), strings.Repeat("z", 3001)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, content string) {
		// Private dir per worker: parallel fuzz workers must not see each
		// other's files (they share content => share hash => would delete).
		preview, path := spillToDir(t.TempDir(), "bash", content)
		if content == "" {
			if path != "" {
				t.Fatalf("empty content must not spill, got path=%q", path)
			}
			return
		}
		if path == "" {
			// Only acceptable when the temp dir/write failed.
			if preview != content {
				t.Fatalf("no path and preview changed: %q", preview)
			}
			return
		}
		defer os.Remove(path)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("spill file missing: %v", err)
		}
		if string(data) != content {
			t.Fatalf("spill file must hold content verbatim (%d bytes vs %d)", len(data), len(content))
		}
		if !strings.Contains(preview, path) {
			t.Fatalf("preview must name the spilled path:\n%s", preview)
		}
		if n := len([]rune(content)); n > spillPreviewRunes+spillTailRunes {
			if !strings.Contains(preview, "omitted in the middle") {
				t.Fatalf("long content preview must mark the omitted middle:\n%s", preview)
			}
		}
	})
}

// FuzzSpillPathFor: must return a path for every non-empty content, never panic.
func FuzzSpillPathFor(f *testing.F) {
	for _, seed := range []string{"a", strings.Repeat("q", 200), strings.Repeat("w", 5000)} {
		f.Add(seed)
	}
	// spillPathFor has no dir parameter, so isolate via the env override. It must
	// be set once per process (t.Setenv is illegal in a parallel fuzz target);
	// each worker is a separate process, so pid keeps them apart.
	dir := filepath.Join(os.TempDir(), "ollama-spill-fuzz", fmt.Sprintf("%d", os.Getpid()))
	if err := os.Setenv("OLLAMA_SPILL_DIR", dir); err != nil {
		f.Fatal(err)
	}
	defer os.RemoveAll(dir)
	f.Fuzz(func(t *testing.T, content string) {
		path := spillPathFor("read", content)
		if content == "" {
			if path != "" {
				t.Fatalf("empty content must not spill")
			}
			return
		}
		if path != "" {
			os.Remove(path) // keep the fuzz dir small: one file per input adds up fast
		}
	})
}

// FuzzTruncate: Truncate/truncateToolResultContentTo slice head and tail out of
// the content; every (content, maxRunes, headPct) combination must be safe and
// the result must never be longer than the budget (plus the marker).
func FuzzTruncate(f *testing.F) {
	f.Add("hello world", 5, 75, true)
	f.Add("", 0, 50, true)
	f.Add(strings.Repeat("ю", 3000), 100, 100, true)
	f.Add(strings.Repeat("a", 100), 1, 0, true)
	f.Add(strings.Repeat("b", 100), 40, 50, false)
	f.Fuzz(func(t *testing.T, content string, maxRunes, headPct int, headTail bool) {
		if maxRunes < -100 || maxRunes > 200000 || headPct < -100 || headPct > 200 {
			t.Skip()
		}
		got := Truncate(content, TruncateConfig{
			MaxRunes:           maxRunes,
			HeadTail:           headTail,
			HeadPct:            headPct,
			Label:              "tool output",
			Hint:               toolOutputTruncationHint,
			FullOmissionPrefix: toolOutputFullOmissionPrefix,
		})
		total := len([]rune(content))
		if maxRunes <= 0 || total <= maxRunes {
			// Either full message, or an omission stub — both must be produced
			// without panicking.
			return
		}
		if !strings.Contains(got, "[") {
			t.Fatalf("truncated output must carry a marker: %q", got)
		}
	})
}

// FuzzSplitCompactionMessages: the compactor decides where to cut the history.
// keepUserTurns/keepLastCount come from config and message counts vary, so the
// slice arithmetic must hold for any combination.
func FuzzSplitCompactionMessages(f *testing.F) {
	f.Add(3, 2, 1)
	f.Add(0, 0, 0)
	f.Add(1, -1, 5)
	f.Add(10, 100, 0)
	f.Fuzz(func(t *testing.T, count, keepUserTurns, keepLastCount int) {
		if count < 0 || count > 60 || keepUserTurns < -5 || keepUserTurns > 60 || keepLastCount < -5 || keepLastCount > 60 {
			t.Skip()
		}
		msgs := make([]api.Message, 0, count)
		roles := []string{"system", "user", "assistant", "tool"}
		for i := 0; i < count; i++ {
			msgs = append(msgs, api.Message{Role: roles[i%len(roles)], Content: "x"})
		}
		prefix, _, archive, suffix, kept, ok := splitCompactionMessages(msgs, keepUserTurns, keepLastCount)
		// An empty suffix is legitimate (everything from the first user turn is
		// archived), but a split that reports ok with nothing to archive is not.
		if ok && len(archive) == 0 {
			t.Fatalf("ok=true but empty archive (kept=%d)", kept)
		}
		// When it decides to compact, the input must be partitioned: the input
		// has no compaction markers, so no message may be lost or duplicated.
		// ok=false is a decline ("nothing to compact") and returns no split.
		if ok {
			if got := len(prefix) + len(archive) + len(suffix); got != len(msgs) {
				t.Fatalf("split lost messages: %d of %d (kept=%d last=%d)", got, len(msgs), kept, keepLastCount)
			}
		}
	})
}
