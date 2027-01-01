// Command lama — быстрый запуск полноценного TUI (bubbletea) с моделью.
//
// Использование:
//
//	lama                          → TUI с моделью из LAMA_MODEL (обязательная переменная)
//	lama mymodel [PROMPT...]      → TUI с моделью "mymodel" (PROMPT = стартовое сообщение)
//	lama hibernate-cancel [ID|all] [--keep-note] → отменить ожидающий сон
//	lama -v|--version             → вывести версию (ldflags) и выйти
//	lama -h|--help               → вывести справку и выйти
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/ollama/ollama/cmd"
	"github.com/ollama/ollama/envconfig"
	"github.com/ollama/ollama/version"
)

func main() {
	// -v/--version/-version: print the ldflags version and exit. Checked
	// before LAMA_MODEL so `lama --version` works without a configured model
	// (same behaviour as `ollama --version`).
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "-v", "--version", "-version":
			fmt.Printf("lama version is %s\n", version.Version)
			return
		case "-h", "--help":
			fmt.Print(usage)
			return
		}
	}
	// hibernate-cancel живёт в общем пакете cmd (снапшоты одни на ollama и lama),
	// поэтому команда доступна и здесь — иначе сон, начатый в lama, пришлось
	// бы отменять бинарником ollama.
	if len(os.Args) > 1 && (os.Args[1] == "hibernate-cancel" || os.Args[1] == "hibernateCancel") {
		keep := false
		var rest []string
		for _, a := range os.Args[2:] {
			if a == "--keep-note" || a == "-keep-note" {
				keep = true
				continue
			}
			rest = append(rest, a)
		}
		if len(rest) > 1 {
			os.Stderr.WriteString("lama hibernate-cancel: expected at most one ID (or \"all\")\n")
			os.Exit(2)
		}
		if err := cmd.HibernateCancelHandler(rest, keep); err != nil {
			os.Stderr.WriteString("lama: " + err.Error() + "\n")
			os.Exit(1)
		}
		return
	}

	// LAMA_MODEL — обязательная (process env / ~/.ollama/env / /etc/ollama/env),
	// встроенного fallback'а нет.
	model := envconfig.Var("LAMA_MODEL")
	if model == "" {
		os.Stderr.WriteString("lama: LAMA_MODEL is not set (process env / ~/.ollama/env / /etc/ollama/env) — specify the TUI model\n")
		os.Exit(2)
	}

	args := os.Args[1:]
	// lama MODEL [PROMPT...] — the prompt is optional and mirrors
	// `ollama tui MODEL PROMPT`; the hibernate watcher relaunches the model
	// this way, delivering its parsed wake note as the first message.
	var initialPrompt string
	if len(args) > 0 {
		model = args[0]
		initialPrompt = strings.Join(args[1:], " ")
	}

	if err := cmd.LaunchModelTUI(model, initialPrompt); err != nil {
		os.Stderr.WriteString("lama: " + err.Error() + "\n")
		os.Exit(1)
	}
}

const usage = `lama — quick TUI launcher for a model.

Usage:
  lama                          TUI with the model from LAMA_MODEL (required)
  lama MODEL [PROMPT...]       TUI with MODEL; PROMPT is the first message
  lama -v|--version            print version (ldflags) and exit
  lama -h|--help              print this help and exit
  lama hibernate-cancel [ID|all] [--keep-note]
                              cancel a pending hibernation
`
