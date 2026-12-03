package server

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// [voron] Per-model system prompts for external providers.
//
// Directory layout: <configDir>/external_prompts/<provider_name>/<model_id>.md
//
// Example: ~/.ollama/external_prompts/proxyapi/deepseek_deepseek-v4.1-flash-1017.md
//          (slashes in model ID are replaced with underscores for filesystem safety)
//
// Resolution order per request:
//  1. Per-model file: <configDir>/external_prompts/<provider>/<model>.md
//  2. Global fallback: external_system_prompt() (the universal prompt from
//     ~/.ollama/external_system_prompt.md or equivalent path)
//
// Prompt caching: since each model gets a STABLE file whose content does not
// change between requests, the provider-side prefix cache works optimally —
// same system prompt bytes every time → cached after first call.

const externalPromptsDirName = "external_prompts"

// sanitizeModelIDForPath converts a model ID like "deepseek/deepseek-v4.1-flash-1017"
// into a safe filename: "deepseek_deepseek-v4.1-flash-1017.md"
func sanitizeModelIDForPath(modelID string) string {
	safe := strings.ReplaceAll(modelID, "/", "_")
	// Also replace any other path-unsafe characters
	var b strings.Builder
	for _, r := range safe {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteRune('_')
		}
	}
	return b.String() + ".md"
}

// perModelSystemPrompt returns the per-model prompt text, or "" if not found.
func perModelSystemPrompt(providerName, modelID string) string {
	configDir := externalPromptConfigDir()
	if configDir == "" {
		return ""
	}

	promptPath := filepath.Join(configDir, externalPromptsDirName, providerName, sanitizeModelIDForPath(modelID))
	info, err := os.Stat(promptPath)
	if err != nil || info.IsDir() {
		return "" // fall through to global prompt
	}

	data, err := os.ReadFile(promptPath)
	if err != nil {
		slog.Warn("external prompts: cannot read per-model file", "path", promptPath, "error", err)
		return ""
	}

	text := strings.TrimSpace(string(data))
	if text == "" {
		slog.Debug("external prompts: per-model file is empty", "path", promptPath)
		return ""
	}

	slog.Debug("external prompts: loaded per-model prompt", "provider", providerName, "model", modelID, "bytes", len(text))
	return text
}

// externalModelSystemPrompt resolves the system prompt for a specific external model.
// Per-model file first, then global fallback. Returns "" if neither exists.
func externalModelSystemPrompt(providerName, modelID string) string {
	if p := perModelSystemPrompt(providerName, modelID); p != "" {
		return p
	}
	return externalSystemPrompt() // global fallback (existing behavior)
}

// ensureExternalPromptsDirs creates the external_prompts/<provider> directory
// for each configured provider and writes a README explaining the structure.
// Called once at startup after loadProviders(). Uses FICTIONAL example providers
// in the template so real names don't leak into docs. Idempotent: existing files
// are never overwritten.
func ensureExternalPromptsDirs() {
	configDir := externalPromptConfigDir()
	if configDir == "" {
		return
	}

	base := filepath.Join(configDir, externalPromptsDirName)
	if _, err := os.Stat(base); err == nil {
		return // already initialized on a prior run
	}

	providersMu.RLock()
	var names []string
	for _, p := range loadedProviders {
		if strings.TrimSpace(p.Name) != "" {
			names = append(names, p.Name)
		}
	}
	providersMu.RUnlock()

	// Create base directory + per-provider subdirs
	for _, name := range names {
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			slog.Warn("external prompts: mkdir failed", "dir", dir, "error", err)
		}
	}

	// Write a template README with fictional examples (idempotent — only if not present)
	readmePath := filepath.Join(base, "README.md")
	if _, err := os.Stat(readmePath); os.IsNotExist(err) {
		content := externalPromptsTemplate()
		if werr := os.WriteFile(readmePath, []byte(content), 0o644); werr != nil {
			slog.Warn("external prompts: template write failed", "path", readmePath, "error", werr)
		} else {
			slog.Info("external prompts: created directory structure + README", "base", base, "providers", names)
		}
	}
}

// externalPromptsTemplate is the instructional content written on first run.
// Uses FICTIONAL provider/model names to avoid leaking real config into docs.
func externalPromptsTemplate() string {
	return `# External Provider — Per-Model System Prompts

Каждый внешний API провайдер получает СВОЙ system prompt для конкретной модели.

## Структура каталога:

    external_prompts/
    ├── <provider_name>/
    │   └── <model_id>.md        ← пер-модельный prompt (optional)
    ├── README.md                ← этот файл (создаётся автоматически)
    └── ...                      ← один подкаталог на каждый провайдер из providers.json

## Как работает:

1. При запросе к внешней модели сервер ищет:
   external_prompts/<provider>/<model>.md → если есть, использует его как system prompt.
2. Если файла нет → fallback на глобальный prompt (external_system_prompt.md).
3. Prompt STABLE между запросами к той же модели → **prompt caching работает!**

## Имена файлов:

- "/" в model ID заменяется "_" для безопасности файловой системы:
  - "deepseek/deepseek-v4.1-flash-1017" → файл "deepseek_deepseek-v4.1-flash-1017.md"
  - "perplexity/sonar" → файл "perplexity_sonar.md"

## Пример (вымышленные провайдеры — не реальные):

    external_prompts/
    ├── example_provider_a/
    │   └── model_xyz_large.md          ← prompt для Model XYZ Large через Provider A
    │   └── model_abc_small.md          ← prompt для Model ABC Small через Provider A
    └── example_provider_b/
        └── model_def_turbo.md          ← prompt для Model DEF Turbo через Provider B

## Почему это важно:

- Разные модели (например DeepSeek vs Perplexity) требуют РАЗНЫХ инструкций.
  Глобальный "один prompt на всех" — компромисс, а per-model файл — точность.
- STABLE content = провайдер кэширует префикс запроса → экономия токенов на prompt-side.

## Правила:

- Файлы .md, UTF-8, обычный текст (без markdown render'а на стороне модели).
- Не менять файл во время активной сессии — это сломает prefix cache у провайдера.
  Правки вносите между сессиями / при пересборке.
- Файл можно оставить пустым → сервер использует глобальный prompt (fallback).

`
}
