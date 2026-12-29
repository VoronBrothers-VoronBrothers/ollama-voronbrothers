package tools

import (
	"testing"
)

func TestResolveClickPixelsFullScreen(t *testing.T) {
	// 1920x1080: 0.5 -> 960, 540; 0 -> 0; 1 -> last pixel.
	px, py, err := resolveClickPixels(0.5, 0.5, 0, 0, 0, 0, 1920, 1080)
	if err != nil || px != 960 || py != 540 {
		t.Fatalf("resolveClickPixels(0.5,0.5) = %d,%d err=%v, want 960,540", px, py, err)
	}
	px, py, err = resolveClickPixels(0, 0, 0, 0, 0, 0, 1920, 1080)
	if err != nil || px != 0 || py != 0 {
		t.Fatalf("resolveClickPixels(0,0) = %d,%d err=%v, want 0,0", px, py, err)
	}
	px, py, err = resolveClickPixels(1, 1, 0, 0, 0, 0, 1920, 1080)
	if err != nil || px != 1919 || py != 1079 {
		t.Fatalf("resolveClickPixels(1,1) = %d,%d err=%v, want 1919,1079", px, py, err)
	}
}

func TestResolveClickPixelsCrop(t *testing.T) {
	// Crop origin (100,50), 200x100: norm 0.5,0.5 -> 200,100.
	px, py, err := resolveClickPixels(0.5, 0.5, 100, 50, 200, 100, 1920, 1080)
	if err != nil || px != 200 || py != 100 {
		t.Fatalf("crop resolve = %d,%d err=%v, want 200,100", px, py, err)
	}
}

func TestResolveClickPixelsOutOfRange(t *testing.T) {
	if _, _, err := resolveClickPixels(-0.1, 0.5, 0, 0, 0, 0, 1920, 1080); err == nil {
		t.Fatal("expected error for x_norm < 0")
	}
	if _, _, err := resolveClickPixels(0.5, 1.5, 0, 0, 0, 0, 1920, 1080); err == nil {
		t.Fatal("expected error for y_norm > 1")
	}
	if _, _, err := resolveClickPixels(0.5, 0.5, 1900, 0, 200, 100, 1920, 1080); err == nil {
		t.Fatal("expected error for crop pixel outside screen")
	}
	if _, _, err := resolveClickPixels(0.5, 0.5, 0, 0, 200, 0, 1920, 1080); err == nil {
		t.Fatal("expected error for partial crop")
	}
}

func TestClickRequiresApproval(t *testing.T) {
	if !(&Click{}).RequiresApproval(nil) {
		t.Fatal("click must require approval")
	}
}

func TestClickApprovalScopeExact(t *testing.T) {
	c := &Click{}
	s1 := c.ApprovalScope(map[string]any{"x_norm": 0.5, "y_norm": 0.5})
	s2 := c.ApprovalScope(map[string]any{"x_norm": 0.5, "y_norm": 0.5})
	s3 := c.ApprovalScope(map[string]any{"x_norm": 0.6, "y_norm": 0.5})
	if s1 != s2 || s1 == s3 {
		t.Fatalf("approval scope: same=%q diff=%q", s1, s3)
	}
}

func TestNormToPixel(t *testing.T) {
	if normToPixel(0.5, 1920) != 960 {
		t.Fatalf("normToPixel(0.5,1920)=%d want 960", normToPixel(0.5, 1920))
	}
	if normToPixel(1, 1080) != 1079 {
		t.Fatalf("normToPixel(1,1080)=%d want 1079", normToPixel(1, 1080))
	}
	if normToPixel(-1, 1920) != 0 {
		t.Fatalf("normToPixel(-1,1920)=%d want 0", normToPixel(-1, 1920))
	}
}

func TestScaledDims(t *testing.T) {
	w, h := scaledDims(1920, 1080, 1568)
	if w != 1568 || h < 800 || h > 900 {
		t.Fatalf("scaledDims(1920,1080,1568)=%dx%d want 1568x~882", w, h)
	}
	w, h = scaledDims(800, 600, 1920)
	if w != 800 || h != 600 {
		t.Fatalf("scaledDims under cap changed: %dx%d", w, h)
	}
}
