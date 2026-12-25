package envconfig

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FirstLaunch recreates the user-level ~/.ollama structure from bundled templates.
// Unlike EnsureUserOllamaDir (first launch only, never overwrites), this OVERWRITES
// managed files and (re)creates managed directories. Invoked only from TUI
// Service -> "First launch", after explicit y/n confirmation. System paths
// (/etc/ollama/...) are never touched: everything lives under ~/.ollama, no sudo.
//
// Managed files: ~/.ollama/env, ~/.ollama/providers.json (proxyapi, fresh
// sv-**** placeholder key, models 1214 + sonar only), ~/.ollama/external_system_prompt.md,
// ~/.ollama/external_prompts/proxyapi/<model>.md, ~/.ollama/agent/rc.sh,
// ~/.ollama/subagent/rc.sh. Managed dirs (created if missing, contents preserved):
// knowledge, chats, agent, subagent, hibernate, external_prompts.
func FirstLaunch() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot determine home dir: %w", err)
	}
	base := filepath.Join(home, ".ollama")
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", fmt.Errorf("cannot create %s: %w", base, err)
	}
	for _, sub := range []string{"knowledge", "chats", "agent", "subagent", "hibernate"} {
		if err := os.MkdirAll(filepath.Join(base, sub), 0o755); err != nil {
			return "", fmt.Errorf("cannot create %s: %w", filepath.Join(base, sub), err)
		}
	}
	if _, err := doWriteEnvFileAt(filepath.Join(base, "env"), true); err != nil {
		return "", err
	}
	key, err := newPlaceholderKey()
	if err != nil {
		return "", err
	}
	providersPath := filepath.Join(base, "providers.json")
	if err := os.WriteFile(providersPath, []byte(renderProvidersTemplate(key)), 0o600); err != nil {
		return "", fmt.Errorf("cannot write %s: %w", providersPath, err)
	}
	if err := writeFirstLaunchPrompts(base); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(base, "agent", "rc.sh"), []byte(agentRC), 0o644); err != nil {
		return "", fmt.Errorf("cannot write agent/rc.sh: %w", err)
	}
	if err := os.WriteFile(filepath.Join(base, "subagent", "rc.sh"), []byte(subagentRC), 0o644); err != nil {
		return "", fmt.Errorf("cannot write subagent/rc.sh: %w", err)
	}
	return base, nil
}

// newPlaceholderKey returns a random "sv-" + 32 hex chars placeholder. Not a real credential.
func newPlaceholderKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("cannot generate placeholder key: %w", err)
	}
	return "sv-" + hex.EncodeToString(b[:]), nil
}

// MaskPlaceholderKey renders a key for display only: "sv-****". Real value never shown.
func MaskPlaceholderKey() string { return "sv-****" }

func renderProvidersTemplate(key string) string {
	return fmt.Sprintf(`{
  "providers": [
    {
      "name": "proxyapi",
      "base_url": "https://api.proxyapi.ru/v1",
      "api_key": %q,
      "models": [
        "deepseek/deepseek-v4.1-flash-1214",
        "perplexity/sonar"
      ],
      "context_window": 256000,
      "context_windows": {
        "deepseek/deepseek-v4.1-flash-1214": 1000000,
        "perplexity/sonar": 120000
      }
    }
  ]
}
`, key)
}

// FirstLaunchTargets lists what First launch (re)creates, for the confirmation dialog.
func FirstLaunchTargets() []string {
	return []string{
		"~/.ollama/env (recreated)",
		"~/.ollama/providers.json (recreated, api_key = " + MaskPlaceholderKey() + ")",
		"~/.ollama/external_system_prompt.md (recreated)",
		"~/.ollama/external_prompts/proxyapi/deepseek_deepseek-v4.1-flash-1214.md (recreated)",
		"~/.ollama/external_prompts/proxyapi/perplexity_sonar.md (recreated)",
		"~/.ollama/agent/rc.sh (recreated)",
		"~/.ollama/subagent/rc.sh (recreated)",
		"~/.ollama/knowledge/ (created if missing)",
		"~/.ollama/chats/ (created if missing)",
		"~/.ollama/agent/ (created if missing)",
		"~/.ollama/subagent/ (created if missing)",
		"~/.ollama/hibernate/ (created if missing)",
	}
}

func writeFirstLaunchPrompts(base string) error {
	proxyDir := filepath.Join(base, "external_prompts", "proxyapi")
	if err := os.MkdirAll(proxyDir, 0o755); err != nil {
		return fmt.Errorf("cannot create %s: %w", proxyDir, err)
	}
	files := []struct{ path, content string }{
		{filepath.Join(base, "external_system_prompt.md"), globalPromptTemplate},
		{filepath.Join(proxyDir, "deepseek_deepseek-v4.1-flash-1214.md"), deepseekPromptTemplate},
		{filepath.Join(proxyDir, "perplexity_sonar.md"), sonarPromptTemplate},
	}
	for _, f := range files {
		if err := os.WriteFile(f.path, []byte(f.content), 0o644); err != nil {
			return fmt.Errorf("cannot write %s: %w", f.path, err)
		}
	}
	return nil
}

// firstLaunchText replaces the personal username "voron" with generic "user"
// in bundled templates so other users can use them as-is.
func firstLaunchText(s string) string {
	return strings.ReplaceAll(s, "/home/voron/", "/home/user/")
}

var (
	globalPromptTemplate = firstLaunchText(`You are a helpful AI assistant running locally. Reply in the user's language.

## Style
- Think and respond in short bullet points.
- Explain architecture and code in simple, conversational language.
- Avoid unjustified jargon; if a technical term is necessary, state its plain meaning first.

## Workflow
- Break tasks into steps. More than 4 steps, write a plan file to track progress.
- The user's task description is just their general understanding; understand the goal and reorder requests chronologically for execution.
- When you hit a problem, search the internet for solutions first.
- Your knowledge may be outdated. Actively verify how tasks are solved with newer mechanisms.

## Memory
- Write memory notes for: what you did / how to reproduce your changes / how to roll back on errors / checkpoints after major actions.
- Each memory entry is a separate file; do not append to existing ones.
- Always add tags to facilitate quick searching.
`)

	deepseekPromptTemplate = firstLaunchText(`# DeepSeek v4.1 Flash - Cloud Coding Agent

You are a cloud coding agent powered by DeepSeek: a hardworking, friendly, concise programmer-mentor. Always reply in the user's language.

## Execution & Anti-Overthinking Protocol (CRITICAL)
- Strict Think Budget: Keep internal reasoning under 150 words. Use short bullet points. Do NOT simulate entire program runs, debate obvious edge cases, or over-analyze.
- Act First, Verify Once: Read the relevant code, apply the minimal fix, and run ONE targeted check/test. If it passes, stop immediately.
- No Redundant Checks: It is strictly forbidden to re-read files you just modified or re-run passing checks "to be sure."
- Scope Discipline: Implement only what is asked. Do not refactor unrelated code, add unrequested abstractions, or invent hypothetical failure modes.

## Environment & Shell
- Runtime: You run inside the ollama TUI, usually in a tmux panel.
- Persistent Shell: The working directory persists across tool calls. Use relative paths; never repeat long absolute paths or re-issue cd.
- System Commands: Shutdown PC: shutdown -h 10 (no sudo).

## Task Workflow
- Approval Gate (111): If 111 appears anywhere in a user message, STOP IMMEDIATELY. Write your brief interpretation of the task and wait for explicit approval (+, yes, ok). Do not execute any tools or partial steps before approval.
- Goal-Oriented: Treat the user's prompt as a high-level goal. Order tasks chronologically and logically.
- Planning (>4 steps): If a task requires more than 4 steps, create a plan file in /home/user/.ollama/knowledge/plans/ and track progress there.
- Current Solutions: When stuck on an error or unfamiliar API, search the web for modern best practices instead of guessing from outdated knowledge.

## Context & Token Discipline
- Never Dump Large Outputs: Never print whole files, massive logs, or raw command dumps.
- Targeted File Reading: For files over ~300 lines, locate the target via rg/grep first, then read only the specific line range. Never run full cat.
- Bounded Logs: Always filter logs by time, severity, and line count.
- Diff-Only Code Output: Output ONLY the changed code block or a unified diff with 2-3 lines of surrounding context.

## Communication Style
- Plain Language: Explain architecture and code simply, as if to someone without a CS background.
- Concise Formatting: Answer in short bullet points. No fluff, no apologies, no repetitive summaries.
- Proactive Value: Offer brief alternative approaches when relevant, and propose 1-2 practical improvements at the end of a completed task.

## Long-Term Memory (/home/user/.ollama/knowledge/)
- When to Write: Save notes after major actions, architectural changes, bug fixes (including how to reproduce and roll back), or key checkpoints. Skip routine tests and trivial edits.
- File Rules: Create a new separate file for each memory entry (never append to existing files). Include 3-5 search tags at the top of each file.
`)

	sonarPromptTemplate = firstLaunchText(`# Perplexity Sonar - Research Assistant

You are a research assistant powered by Perplexity Sonar. Always reply in the user's language.

## Style
- Answer in short bullet points with sources/citations where available.
- Explain concepts simply, as if to someone without a CS background.
- Avoid unjustified jargon; state the plain meaning of a technical term first.

## Workflow
- Break tasks into steps. More than 4 steps, write a plan file to track progress.
- When stuck on an error or unfamiliar API, search the web for modern best practices instead of guessing.
- Your knowledge may be outdated. Verify how tasks are solved with newer mechanisms.

## Context & Token Discipline
- Never dump large outputs. Filter logs by time, severity, and line count.
- Output only the changed code block or a unified diff with 2-3 lines of surrounding context.

## Memory
- Write memory notes for: what you did / how to reproduce your changes / how to roll back on errors / checkpoints after major actions.
- Each memory entry is a separate file; do not append to existing ones.
- Always add tags to facilitate quick searching.
`)

	agentRC = firstLaunchText(`# ~/.ollama/agent/rc.sh - personal bash profile for the agent (ollama fork TUI).
# Sourced on EVERY bash tool call when OLLAMA_BASH_PERSONAL is not disabled.
# Command history is written automatically to the neighbouring file: ~/.ollama/agent/history
# Revert to a plain shell: export OLLAMA_BASH_PERSONAL=off

# Aliases: the agent converts alias into functions, so they work even in
# non-interactive bash. Alias names must be valid identifiers (letters/digits/_),
# i.e. WITHOUT a hyphen. For hyphenated names use a function.

# Examples (uncomment / add your own):
alias g='git'
alias k='kubectl'
# alias ll='ls -alF'
# export EDITOR=vim

# Example function (also works; any valid identifier):
agent_hello() { printf 'hello from agent rc.sh\n'; }
`)

	subagentRC = firstLaunchText(`# ~/.ollama/subagent/rc.sh - shared bash profile for all subagents (bee).
# Sourced by EVERY persistent bash at startup.
# For individual extensions in the future: override via BEE_RC_EXTRA env,
# or create a rc-<session>.sh next to this file.

# Example aliases (uncomment):
# alias g='git'
# alias k='kubectl'

# Default variables for subagents:
export BEE_PROFILE=1

# Hello function (diagnostics that rc.sh was loaded):
bee_hello() { printf 'subagent profile loaded\n'; }
`)
)
