package chat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSaveDocHasSendTimes(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 15, 4, 3, 0, time.Local)
	t1 := time.Date(2026, 11, 29, 15, 4, 9, 0, time.Local)

	m := chatModel{
		opts: Options{Model: "test-model"},
		entries: []chatEntry{
			{role: "user", content: "hello", startedAt: t0},
			{role: "tool", toolID: "x1", content: "should be skipped", startedAt: t0},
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
	if doc.MessageCount != 2 || len(doc.Messages) != 2 {
		t.Fatalf("message count = %d (%d entries), want 2", doc.MessageCount, len(doc.Messages))
	}
	u := doc.Messages[0]
	if u.Role != "user" || u.Content != "hello" || u.SentAt != t0.Format(savedTimeFormat) {
		t.Fatalf("first message = %+v, want user/hello/%s", u, t0.Format(savedTimeFormat))
	}
	a := doc.Messages[1]
	if a.Role != "assistant" || a.Content != "hi there" || a.SentAt != t1.Format(savedTimeFormat) {
		t.Fatalf("second message = %+v, want assistant/hi there/%s (finishedAt fallback)", a, t1.Format(savedTimeFormat))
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
