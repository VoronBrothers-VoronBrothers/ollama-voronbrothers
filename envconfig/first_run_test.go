package envconfig

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The template carries no built-in default model: BEE_AGENT_MODEL / LAMA_MODEL
// are user-provided and required. These guards stop a concrete model name or an
// old placeholder token from leaking back into the written env file.
const (
	envModelPlaceholder = "__DEFAULT_MODEL__"
	legacyDefaultModel  = "deepseek-v4.1-flash-1017"
)

func assertNoBakedInDefault(t *testing.T, s string) {
	t.Helper()
	if strings.Contains(s, envModelPlaceholder) {
		t.Errorf("file contains literal placeholder %q", envModelPlaceholder)
	}
	if strings.Contains(s, legacyDefaultModel) {
		t.Errorf("file contains a baked-in default model name %q", legacyDefaultModel)
	}
}

// The rendered template must not leak placeholders or concrete model names.
func TestRenderedEnvTemplate_NoBakedInDefault(t *testing.T) {
	assertNoBakedInDefault(t, renderedEnvTemplate())
}

// Service→Recreate path: ~/.ollama/env must be written without any baked-in
// default model.
func TestRecreateUserEnvFile_WritesNoBakedInDefault(t *testing.T) {
	setTestHome(t, t.TempDir())
	path, err := RecreateUserEnvFile()
	if err != nil {
		t.Fatalf("RecreateUserEnvFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	assertNoBakedInDefault(t, string(data))
}

// First-launch path (EnsureUserOllamaDir): the env file it seeds must also be
// clean of placeholders and concrete model names.
func TestEnsureUserOllamaDir_WritesNoBakedInDefault(t *testing.T) {
	setTestHome(t, t.TempDir())

	home, _ := os.UserHomeDir()
	envPath := filepath.Join(home, ".ollama", "env")

	// Only run the seed when the file is absent (writeIfMissing is a no-op on
	// an existing file).
	if _, err := os.Stat(envPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be absent before EnsureUserOllamaDir", envPath)
	}

	EnsureUserOllamaDir()

	data, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatalf("read %s: %v", envPath, err)
	}
	assertNoBakedInDefault(t, string(data))
}

func TestFirstLaunch_WritesMaskedProvidersDirsAndPrompts(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)

	// Pre-existing real key must be replaced.
	if err := os.MkdirAll(filepath.Join(home, ".ollama"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ollama", "providers.json"), []byte(`{"providers":[{"api_key":"sk-REALKEY"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	base, err := FirstLaunch()
	if err != nil {
		t.Fatalf("FirstLaunch: %v", err)
	}
	if base != filepath.Join(home, ".ollama") {
		t.Fatalf("unexpected base %q", base)
	}

	data, err := os.ReadFile(filepath.Join(base, "providers.json"))
	if err != nil {
		t.Fatalf("providers.json: %v", err)
	}
	s := string(data)
	if strings.Contains(s, "sk-REALKEY") || strings.Contains(s, "YOUR_API_KEY_HERE") {
		t.Fatalf("providers.json must not keep real/placeholder text\n%s", s)
	}
	if !strings.Contains(s, `"api_key": "sv-`) {
		t.Fatalf("providers.json must use sv- placeholder key\n%s", s)
	}
	if !strings.Contains(s, "deepseek/deepseek-v4.1-flash-1214") || !strings.Contains(s, "perplexity/sonar") {
		t.Fatalf("providers.json missing 1214/sonar\n%s", s)
	}
	if strings.Contains(s, "1017") || strings.Contains(s, "qwen") {
		t.Fatalf("providers.json must keep only 1214 + sonar\n%s", s)
	}

	for _, p := range []string{
		"env",
		"external_system_prompt.md",
		"external_prompts/proxyapi/deepseek_deepseek-v4.1-flash-1214.md",
		"external_prompts/proxyapi/perplexity_sonar.md",
		"agent/rc.sh",
		"subagent/rc.sh",
	} {
		if _, err := os.Stat(filepath.Join(base, p)); err != nil {
			t.Fatalf("expected %s: %v", p, err)
		}
	}
	for _, d := range []string{"knowledge", "chats", "agent", "subagent", "hibernate"} {
		if st, err := os.Stat(filepath.Join(base, d)); err != nil || !st.IsDir() {
			t.Fatalf("expected dir %s: %v", d, err)
		}
	}
	if !strings.Contains(strings.Join(FirstLaunchTargets(), "\n"), "sv-****") {
		t.Fatal("FirstLaunchTargets must mask the key")
	}
	// Templates must use generic "user", never the personal username.
	if strings.Contains(deepseekPromptTemplate, "/home/voron/") || strings.Contains(agentRC, "/home/voron/") {
		t.Fatal("templates must not contain personal paths")
	}
	if !strings.Contains(deepseekPromptTemplate, "/home/user/.ollama/knowledge/plans/") {
		t.Fatal("deepseek template should use /home/user paths")
	}
}
