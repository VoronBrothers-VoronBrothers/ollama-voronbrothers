package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/manifest"
	"github.com/ollama/ollama/types/model"
)

func TestHibernateWakeFromOptions(t *testing.T) {
	if got := hibernateWakeFromOptions(nil); got != "" {
		t.Fatalf("nil opts = %q", got)
	}
	if got := hibernateWakeFromOptions(map[string]any{}); got != "" {
		t.Fatalf("empty opts = %q", got)
	}
	if got := hibernateWakeFromOptions(map[string]any{"hibernate_wake": "20261206-153600-123456"}); got != "20261206-153600-123456" {
		t.Fatalf("wake = %q", got)
	}
	if got := hibernateWakeFromOptions(map[string]any{"hibernate_wake": 42}); got != "" {
		t.Fatalf("non-string wake = %q", got)
	}
	if got := hibernateWakeFromOptions(map[string]any{"hibernate_wake": "  "}); got != "" {
		t.Fatalf("blank wake = %q", got)
	}
}

func TestPsHandlerHibernateFlags(t *testing.T) {
	gin.SetMode(gin.TestMode)

	s := Server{
		sched: &Scheduler{
			loaded: map[string]*runnerRef{
				"hib": withModel(&runnerRef{
					runner:          manifest.RunnerLlamaCPP,
					totalSize:       1024,
					vramSize:        1024,
					expiresAt:       time.Now().Add(time.Hour),
					sessionDuration: time.Hour,
					hibernated:      true,
				}, &Model{
					ShortName: "hib-model:latest",
					Digest:    strings.Repeat("a", 64),
					Runner:    manifest.RunnerLlamaCPP,
					Config:    model.ConfigV2{},
				}),
				"awake": withModel(&runnerRef{
					runner:          manifest.RunnerLlamaCPP,
					totalSize:       1024,
					vramSize:        1024,
					expiresAt:       time.Now().Add(time.Hour),
					sessionDuration: time.Hour,
					hibernateWake:   "20261206-153600-123456",
				}, &Model{
					ShortName: "awake-model:latest",
					Digest:    strings.Repeat("b", 64),
					Runner:    manifest.RunnerLlamaCPP,
					Config:    model.ConfigV2{},
				}),
			},
		},
	}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/api/ps", nil)

	s.PsHandler(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", w.Code, w.Body.String())
	}
	var resp api.ProcessResponse
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Models) != 2 {
		t.Fatalf("model count = %d, want 2", len(resp.Models))
	}
	var hib, awake bool
	for _, m := range resp.Models {
		if m.Hibernated {
			hib = true
			if m.HibernateWake != "" {
				t.Fatalf("hibernated model should not carry a wake id: %+v", m)
			}
		}
		if m.HibernateWake == "20261206-153600-123456" {
			awake = true
		}
	}
	if !hib {
		t.Fatal("expected a [hibernated] row")
	}
	if !awake {
		t.Fatal("expected an [awoke:...] row")
	}
}

func TestMarkHibernated(t *testing.T) {
	m := &Model{
		Name:      "test-model:latest",
		ShortName: "test-model:latest",
		Config:    model.ConfigV2{},
	}
	r := withModel(&runnerRef{}, m)
	s := Scheduler{loaded: map[string]*runnerRef{
		schedulerModelKey(m): r,
	}}
	s.markHibernated(m)
	r.refMu.Lock()
	got := r.hibernated
	r.refMu.Unlock()
	if !got {
		t.Fatal("runner should be flagged hibernated")
	}
	// Unknown model must not panic and must not flag anything.
	s.markHibernated(&Model{Name: "other:latest"})
}
