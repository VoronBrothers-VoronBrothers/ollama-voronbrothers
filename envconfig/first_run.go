package envconfig

import (
	"fmt"
	"os"
	"path/filepath"
)

// envFileTemplate is the reference text written to /etc/ollama/env and to
// ~/.ollama/env. It is generated from the variable registry in registry.go,
// which is the single place where global variables are declared.
var envFileTemplate = EnvFileTemplate()

// EnsureEnvFile creates /etc/ollama/env with full documentation if it doesn't
// exist yet. Non-fatal: on failure a warning is printed and false is returned.
func EnsureEnvFile() bool {
	path := filepath.Join("/etc", "ollama", "env")
	if _, err := doWriteEnvFileAt(path, false); err != nil {
		fmt.Fprintf(os.Stderr, "ollama: warning: %v\n", err)
		return false
	}
	return true
}

// RecreateEnvFile overwrites /etc/ollama/env with the full documented reference.
// Returns an error if writing fails.
func RecreateEnvFile() (string, error) {
	return doWriteEnvFileAt(filepath.Join("/etc", "ollama", "env"), true)
}

// UserEnvPath returns the path of the user-level env override file
// (~/.ollama/env), which takes priority over /etc/ollama/env.
func UserEnvPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home dir: %w", err)
	}
	return filepath.Join(home, ".ollama", "env"), nil
}

// RecreateUserEnvFile overwrites ~/.ollama/env with the full documented
// reference. Used from the TUI service section; needs no sudo.
func RecreateUserEnvFile() (string, error) {
	path, err := UserEnvPath()
	if err != nil {
		return "", err
	}
	return doWriteEnvFileAt(path, true)
}

// renderedEnvTemplate returns envFileTemplate ready to write. The template
// no longer carries a built-in default model (BEE_AGENT_MODEL / LAMA_MODEL are
// user-provided, required), so it is returned as-is; this function is kept
// as the single render point for future placeholder needs.
func renderedEnvTemplate() string {
	return envFileTemplate
}

// doWriteEnvFileAt writes the reference template to path. With force=false an
// existing file is left untouched (returns its path, nil).
func doWriteEnvFileAt(path string, force bool) (string, error) {
	if !force {
		if _, err := os.Stat(path); err == nil {
			return path, nil // already exists, don't touch the user's config
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", fmt.Errorf("cannot create %s: %w", dir, err)
	}

	// The template is written as-is (no placeholders left to render).
	content := renderedEnvTemplate()
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		return "", fmt.Errorf("cannot write %s: %w", path, err)
	}

	if !force {
		fmt.Fprintf(os.Stderr, "ollama: created default config at %s (edit to customize)\n", path)
	}
	return path, nil
}

const providersTemplate = `{
  "providers": [
    {
      "name": "proxyapi",
      "base_url": "https://api.proxyapi.ru/v1",
      "api_key": "YOUR_API_KEY_HERE",
      "models": [
        "deepseek/deepseek-v4.1-flash-1017",
        "perplexity/sonar"
      ],
      "context_window": 256000,
      "context_windows": {
        "deepseek/deepseek-v4.1-flash-1017": 1000000,
        "perplexity/sonar": 120000
      }
    }
  ]
}
`

const externalPromptTemplate = `You are a helpful AI assistant running locally. Reply in the user's language.

## Style
- Think and respond in short bullet points.
- Explain architecture and code in simple, conversational English.
- Avoid unjustified jargon; if a technical term is necessary, state its plain meaning first.

## Workflow
- Break tasks into steps. More than 4 steps → write a plan file to track progress.
- The user's task description is just their general understanding; understand the goal and reorder requests chronologically for execution.
- When you hit a problem, search the internet for solutions first.
- Your knowledge may be outdated. Actively verify how tasks are solved with newer mechanisms.

## Memory
- Write memory notes for: what you did / how to reproduce your changes / how to roll back on errors / checkpoints after major actions.
- Each memory entry is a separate file; do not append to existing ones.
- Always add tags to facilitate quick searching.
`

// EnsureUserOllamaDir creates the user-level ~/.ollama directory structure on
// first launch. It only creates files/dirs that don't already exist, never
// overwrites user content:
//
//	~/.ollama/env                        — env reference (all commented out)
//	~/.ollama/providers.json             — external providers config template
//	~/.ollama/external_system_prompt.md  — universal system prompt stub
//	~/.ollama/chats/                     — chat save directory (empty)
//	~/.ollama/knowledge/                 — knowledge base directory (empty)
func EnsureUserOllamaDir() {
	var home string
	if h, err := os.UserHomeDir(); err == nil {
		home = h
	} else {
		return // cannot determine home; non-fatal
	}

	base := filepath.Join(home, ".ollama")

	// Create base directory.
	if err := os.MkdirAll(base, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "ollama: warning: cannot create %s: %v\n", base, err)
		return
	}

	// Empty directories (no files inside).
	for _, sub := range []string{"chats", "knowledge"} {
		dir := filepath.Join(base, sub)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			_ = os.MkdirAll(dir, 0755)
		}
	}

	// env file — the same template as /etc/ollama/env (no placeholders left).
	envPath := filepath.Join(base, "env")
	writeIfMissing(envPath, []byte(renderedEnvTemplate()), 0644)

	// providers.json — example with placeholder key.
	providersPath := filepath.Join(base, "providers.json")
	writeIfMissing(providersPath, []byte(providersTemplate), 0600)

	// external_system_prompt.md — short general stub.
	promptPath := filepath.Join(base, "external_system_prompt.md")
	writeIfMissing(promptPath, []byte(externalPromptTemplate), 0644)
}

// writeIfMissing creates the file at path with content if it doesn't already exist.
func writeIfMissing(path string, content []byte, perm os.FileMode) {
	if _, err := os.Stat(path); err == nil {
		return // already exists, don't touch
	}
	if err := os.WriteFile(path, content, perm); err != nil {
		fmt.Fprintf(os.Stderr, "ollama: warning: cannot create %s: %v\n", path, err)
	} else {
		fmt.Fprintf(os.Stderr, "ollama: created default %s (edit to customize)\n", filepath.Base(path))
	}
}
