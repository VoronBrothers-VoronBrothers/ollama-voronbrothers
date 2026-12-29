package tools

import (
	"testing"
)

func TestPointerToolsRequireApproval(t *testing.T) {
	for _, tool := range []struct {
		name string
		tool interface {
			RequiresApproval(map[string]any) bool
		}
	}{
		{"focus_window", &FocusWindow{}},
		{"type", &Type{}},
		{"key", &Key{}},
		{"scroll", &Scroll{}},
		{"drag", &Drag{}},
	} {
		if !tool.tool.RequiresApproval(nil) {
			t.Fatalf("%s must require approval", tool.name)
		}
	}
	if (&Windows{}).RequiresApproval(nil) || (&Hover{}).RequiresApproval(nil) {
		t.Fatal("windows/hover must not require approval (read-only)")
	}
}

func TestPointerApprovalScopes(t *testing.T) {
	if (&Type{}).ApprovalScope(map[string]any{"text": "a"}) == (&Type{}).ApprovalScope(map[string]any{"text": "b"}) {
		t.Fatal("type scope must differ by text")
	}
	if (&Key{}).ApprovalScope(map[string]any{"keys": "ctrl+l"}) == (&Key{}).ApprovalScope(map[string]any{"keys": "Return"}) {
		t.Fatal("key scope must differ by keys")
	}
	d1 := (&Drag{}).ApprovalScope(map[string]any{"x_norm1": 0.1, "y_norm1": 0.1, "x_norm2": 0.2, "y_norm2": 0.2})
	d2 := (&Drag{}).ApprovalScope(map[string]any{"x_norm1": 0.1, "y_norm1": 0.1, "x_norm2": 0.3, "y_norm2": 0.2})
	if d1 == d2 {
		t.Fatal("drag scope must differ by end point")
	}
}

func TestResolveNormOutOfRange(t *testing.T) {
	// Must reject before touching xdotool; geometry is only queried for valid coords.
	if _, _, err := resolveNormToPixel(t.Context(), -0.1, 0.5); err == nil {
		t.Fatal("expected error for x_norm < 0")
	}
	if _, _, err := resolveNormToPixel(t.Context(), 0.5, 1.5); err == nil {
		t.Fatal("expected error for y_norm > 1")
	}
}

func TestWindowAtPointLive(t *testing.T) {
	// The Konsole window occupies most of the screen; (960,540) should hit some window.
	id, err := windowAtPoint(t.Context(), 960, 540)
	if err != nil {
		t.Skipf("no window at (960,540) in this X session: %v", err)
	}
	if id == "" {
		t.Fatal("windowAtPoint returned empty id")
	}
	t.Logf("window at (960,540) = %s", id)
}
