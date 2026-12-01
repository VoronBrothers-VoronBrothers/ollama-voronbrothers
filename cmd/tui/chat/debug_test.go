package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreagent "github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

func TestSaveDocHasSendTimes(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 15, 4, 3, 0, time.Local)
	t1 := time.Date(2026, 11, 29, 15, 4, 9, 0, time.Local)

	m := chatModel{
		opts: Options{Model: "test-model"},
		entries: []chatEntry{
			{role: "user", content: "hello", startedAt: t0},
			{role: "thinking", content: "pondering", status: "done", startedAt: t0},
			{role: "tool", toolID: "x1", label: "read_file", content: "tree", status: "done", startedAt: t0, finishedAt: t1},
			// no startedAt → falls back to finishedAt
			{role: "assistant", content: "hi there", finishedAt: t1},
		},
	}

	doc := m.saveDoc()
	if doc.Model != "test-model" {
		t.Fatalf("model = %q, want test-model", doc.Model)
	}
	if doc.SavedAt == "" {
		t.Fatal("saved_at is empty")
	}
	if doc.SessionStart != t0.Format(savedTimeFormat) {
		t.Fatalf("session_start = %q, want %q", doc.SessionStart, t0.Format(savedTimeFormat))
	}
	if doc.MessageCount != 4 || len(doc.Messages) != 4 {
		t.Fatalf("message count = %d (%d entries), want 4 (все блоки)", doc.MessageCount, len(doc.Messages))
	}
	u := doc.Messages[0]
	if u.Role != "user" || u.Content != "hello" || u.SentAt != t0.Format(savedTimeFormat) {
		t.Fatalf("first message = %+v, want user/hello/%s", u, t0.Format(savedTimeFormat))
	}
	th := doc.Messages[1]
	if th.Role != "thinking" || th.Content != "pondering" || th.SentAt != "" {
		t.Fatalf("thinking block = %+v, want no sent_at", th)
	}
	tool := doc.Messages[2]
	if tool.Role != "tool" || tool.Label != "read_file" || tool.SentAt != "" {
		t.Fatalf("tool block = %+v, want label read_file and no sent_at", tool)
	}
	if tool.StartedAt != t0.Format(savedTimeFormat) || tool.FinishedAt != t1.Format(savedTimeFormat) {
		t.Fatalf("tool times = %q/%q, want %q/%q", tool.StartedAt, tool.FinishedAt, t0.Format(savedTimeFormat), t1.Format(savedTimeFormat))
	}
	a := doc.Messages[3]
	if a.Role != "assistant" || a.Content != "hi there" || a.SentAt != t1.Format(savedTimeFormat) {
		t.Fatalf("second message = %+v, want assistant/hi there/%s (finishedAt fallback)", a, t1.Format(savedTimeFormat))
	}
}

// TestSaveDocIncludesRawRequest — /save теперь пишет и полный запрос модели
// (как /save-clear), чтобы файл был самодостаточным.
func TestSaveDocIncludesRawRequest(t *testing.T) {
	m := chatModel{
		opts:     Options{Model: "llama3.2", SystemPrompt: "You are Ollama."},
		messages: []api.Message{{Role: "user", Content: "hello"}},
		entries:  []chatEntry{{role: "user", content: "hello"}},
	}
	doc := m.saveDoc()
	if doc.Request == nil {
		t.Fatal("request block is missing")
	}
	if doc.Request.Model != "llama3.2" {
		t.Fatalf("request model = %q, want llama3.2", doc.Request.Model)
	}
	if len(doc.Request.Messages) != 2 || doc.Request.Messages[0].Role != "system" {
		t.Fatalf("request messages = %+v, want system+user", doc.Request.Messages)
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"request"`) {
		t.Fatalf("marshalled document has no request block:\n%s", data)
	}
}

// TestSaveDocNestedToolGroup — свёрнутая группа инструментов сохраняется с детьми.
func TestSaveDocNestedToolGroup(t *testing.T) {
	m := chatModel{
		opts: Options{Model: "m"},
		entries: []chatEntry{{
			role:   "tool_group",
			label:  "2 tools",
			status: "done",
			tools: []chatEntry{
				{role: "tool", label: "ls", content: "a", status: "done"},
				{role: "tool", label: "cat", content: "b", status: "done"},
			},
		}},
	}
	doc := m.saveDoc()
	if len(doc.Messages) != 1 || doc.Messages[0].Role != "tool_group" {
		t.Fatalf("messages = %+v, want one tool_group", doc.Messages)
	}
	if len(doc.Messages[0].Tools) != 2 || doc.Messages[0].Tools[1].Label != "cat" {
		t.Fatalf("group tools = %+v, want 2 nested tools", doc.Messages[0].Tools)
	}
}

func TestHandleSaveCommandWritesTimestamps(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	m0 := time.Date(2026, 11, 29, 15, 4, 3, 0, time.Local)
	cm := &chatModel{
		opts: Options{Model: "test-model"},
		entries: []chatEntry{
			{role: "user", content: "hello", startedAt: m0},
			{role: "assistant", content: "hi", startedAt: m0.Add(6 * time.Second)},
		},
	}

	nm, _ := cm.handleSaveCommand("my-chat")
	out, ok := nm.(chatModel)
	if !ok {
		t.Fatalf("handleSaveCommand returned %T, want chatModel", nm)
	}

	path := filepath.Join(home, ".ollama", "chats", "my-chat.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("save file not written: %v", err)
	}

	var doc saveDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("saved file is not valid JSON: %v\n%s", err, data)
	}
	if doc.SavedAt == "" || len(doc.Messages) != 2 {
		t.Fatalf("unexpected document: %+v", doc)
	}
	if want := m0.Format(savedTimeFormat); doc.Messages[0].SentAt != want {
		t.Fatalf("user message sent_at = %q, want %q", doc.Messages[0].SentAt, want)
	}
	wantSaved := "saved to " + path
	foundSlashEntry := false
	for _, e := range out.entries {
		if e.role == "slash" && e.content == wantSaved {
			foundSlashEntry = true
			break
		}
	}
	if !foundSlashEntry {
		t.Fatalf("missing slash entry %q in %+v", wantSaved, out.entries)
	}
}

func TestPromptCompactionBudgetLines(t *testing.T) {
	m := chatModel{opts: Options{ContextWindowTokens: 90000}}
	lines := strings.Join(m.promptCompactionBudgetLines(), "\n")
	if !strings.Contains(lines, "ctx window") || !strings.Contains(lines, "compact at") {
		t.Fatalf("missing budget lines: %q", lines)
	}
	// Without a compactor the tool budget falls back to the compaction point,
	// so no divergence warning is rendered.
	if strings.Contains(lines, "diverge") {
		t.Fatalf("unexpected divergence warning: %q", lines)
	}

	// A compactor that resolves the adaptive tier keeps the budgets aligned.
	real := &coreagent.SimpleCompactor{Options: coreagent.CompactionOptions{ContextWindowTokens: 90000}}
	aligned := chatModel{opts: Options{ContextWindowTokens: 90000, Compactor: real}}
	if got := strings.Join(aligned.promptCompactionBudgetLines(), "\n"); strings.Contains(got, "diverge") {
		t.Fatalf("unexpected divergence warning: %q", got)
	}

	// The last triggered compaction (and its reason) is surfaced in /prompt.
	aligned.lastCompactionTrigger = "tool_output"
	if got := strings.Join(aligned.promptCompactionBudgetLines(), "\n"); !strings.Contains(got, "tool_output") {
		t.Fatalf("missing last compaction trigger: %q", got)
	}
	aligned.lastCompactionTrigger = ""
	if got := strings.Join(aligned.promptCompactionBudgetLines(), "\n"); !strings.Contains(got, "none this session") {
		t.Fatalf("missing empty-state trigger line: %q", got)
	}
}
