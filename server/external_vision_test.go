package server

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestBuildOpenAIRequestVisionImages(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	b64 := base64.StdEncoding.EncodeToString(png)
	body, _ := json.Marshal(map[string]any{
		"model": "proxyapi/anthropic/claude-sonnet-4-5",
		"messages": []map[string]any{
			{"role": "user", "content": "Что на картинке?", "images": []string{b64}},
		},
	})
	ext := &externalModelRef{Provider: &ProviderConfig{Name: "proxyapi", BaseURL: "https://api.proxyapi.ru/v1"}, ModelID: "anthropic/claude-sonnet-4-5"}
	out, err := buildOpenAIRequest(ext, body)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	var got struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	last := got.Messages[len(got.Messages)-1]
	s := string(last.Content)
	if !strings.Contains(s, `"type":"image_url"`) || !strings.Contains(s, "data:image/png;base64,"+b64) {
		t.Fatalf("image part missing: %s", s)
	}
	if !strings.Contains(s, `"type":"text"`) {
		t.Fatalf("text part missing: %s", s)
	}
}

func TestProviderSupportsVision(t *testing.T) {
	p := &ProviderConfig{VisionModels: []string{"anthropic/claude-sonnet-4-5"}}
	if !p.SupportsVision("anthropic/claude-sonnet-4-5") || p.SupportsVision("deepseek/deepseek-v4.1-flash-1214") {
		t.Fatal("per-model vision mismatch")
	}
	all := &ProviderConfig{Vision: true}
	if !all.SupportsVision("anything") {
		t.Fatal("provider-wide vision mismatch")
	}
}
