package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
)

// SearchFiles — быстрый поиск текста внутри файлов с помощью ripgrep.
// Поддерживает Go, Python, JS, MD, YAML и любые другие текстовые файлы.
// Использует rg --json для чистого вывода без мусора.
type SearchFiles struct{}

func (SearchFiles) Name() string { return "search_files" }

func (SearchFiles) Description() string {
	return "Fast text search across files using ripgrep. Returns matching lines with file paths and line numbers. " +
		"Excellent for searching code (Go, Python, etc.), configs and documentation. " +
		"Results are capped by limit (default from OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT, 25) with a truncation notice; set files_only=true to get just the list of matching files."
}

func (SearchFiles) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("pattern", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Regular expression pattern to search for (required).",
	})
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Directory or file path to search in. Defaults to current working directory.",
	})
	props.Set("glob", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Optional glob pattern to filter files (e.g. '*.go', '*.py', '*.md').",
	})
	props.Set("limit", api.ToolProperty{
		Type:        api.PropertyType{"integer"},
		Description: "Maximum number of matching lines to return. Default from OLLAMA_AGENT_SEARCH_FILES_DEFAULT_LIMIT (25).",
	})
	props.Set("offset", api.ToolProperty{
		Type:        api.PropertyType{"integer"},
		Description: "Skip the first N matches (for paging together with limit).",
	})
	props.Set("files_only", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Return only the list of files with matches (no line content), like rg -l.",
	})
	return api.ToolFunction{
		Name:        "search_files",
		Description: (SearchFiles{}).Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"pattern"},
		},
	}
}

func (SearchFiles) Execute(_ context.Context, _ agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	pattern, _ := args["pattern"].(string)
	if strings.TrimSpace(pattern) == "" {
		return agent.ToolResult{Content: "Error: 'pattern' cannot be empty"}, nil
	}

	path, _ := args["path"].(string)
	glob, _ := args["glob"].(string)

	limit := int(envconfig.SearchFilesDefaultLimit())
	if limit <= 0 {
		limit = 25
	}
	offset := 0
	if v, ok, err := intReadArg(args, "limit"); err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: %v", err)}, nil
	} else if ok && v > 0 {
		limit = v
	}
	if v, ok, err := intReadArg(args, "offset"); err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: %v", err)}, nil
	} else if ok && v >= 0 {
		offset = v
	}
	filesOnly := false
	if v, ok := args["files_only"].(bool); ok {
		filesOnly = v
	}

	return searchFiles(pattern, path, glob, limit, offset, filesOnly)
}

type rgMatch struct {
	path   string
	lineNo int
	text   string
}

// maxCountPerFile caps per-file matches for rg; enough to get a reliable total
// while keeping memory bounded.
const maxCountPerFile = 100

func searchFiles(pattern, path, glob string, limit, offset int, filesOnly bool) (agent.ToolResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	cmdArgs := []string{"-e", pattern}
	if path != "" {
		cmdArgs = append(cmdArgs, path)
	}
	if glob != "" {
		cmdArgs = append(cmdArgs, "--glob", glob)
	}
	if filesOnly {
		cmdArgs = append([]string{"-l"}, cmdArgs...)
	} else {
		cmdArgs = append([]string{"--json", fmt.Sprintf("--max-count=%d", maxCountPerFile)}, cmdArgs...)
	}

	cmd := exec.CommandContext(ctx, "rg", cmdArgs...)

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return agent.ToolResult{Content: "Search timed out (25 seconds)."}, nil
		}
		// ripgrep возвращает код 1, если ничего не найдено — это нормально
		if stdout.Len() == 0 {
			return agent.ToolResult{Content: fmt.Sprintf("No matches found for: %s", pattern)}, nil
		}
	}

	if stdout.Len() == 0 {
		return agent.ToolResult{Content: fmt.Sprintf("No matches found for: %s", pattern)}, nil
	}

	if filesOnly {
		return agent.ToolResult{Content: renderFileList(stdout.Bytes(), limit, offset)}, nil
	}

	matches := parseRgMatches(stdout.Bytes())
	return agent.ToolResult{Content: renderMatches(matches, limit, offset)}, nil
}

// renderFileList превращает список файлов из `rg -l` в вывод с лимитом и offset.
func renderFileList(data []byte, limit, offset int) string {
	var buf bytes.Buffer
	buf.WriteString("=== Files with matches ===\n")
	files := 0
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		files++
		if files <= offset || files > limit+offset {
			if files == offset+1 && limit > 0 {
				buf.WriteString("… and more files (limited)\n")
			}
			continue
		}
		buf.WriteString(line + "\n")
	}
	if files > limit+offset {
		buf.WriteString(fmt.Sprintf("(+%d more files, increase limit/offset)\n", files-limit-offset))
	}
	return buf.String()
}

// parseRgMatches превращает JSON-вывод rg в список совпадений.
func parseRgMatches(data []byte) []rgMatch {
	var matches []rgMatch
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Type string `json:"type"`
			Data struct {
				Path       struct{ Text string } `json:"path"`
				LineNumber int                   `json:"line_number"`
				Lines      struct{ Text string } `json:"lines"`
			} `json:"data"`
		}
		if err := json.Unmarshal(line, &entry); err != nil {
			continue
		}
		if entry.Type == "match" && entry.Data.Path.Text != "" {
			matches = append(matches, rgMatch{
				path:   entry.Data.Path.Text,
				lineNo: entry.Data.LineNumber,
				text:   strings.TrimSpace(entry.Data.Lines.Text),
			})
		}
	}
	return matches
}

// renderMatches рендерит совпадения с лимитом, offset и указанием на обрезание.
func renderMatches(matches []rgMatch, limit, offset int) string {
	total := len(matches)
	if total == 0 {
		return "No matches found."
	}
	start := offset
	if start >= total {
		return fmt.Sprintf("No matches at offset %d (only %d match(es) found in total).", offset, total)
	}
	end := start + limit
	extra := 0
	if end > total {
		end = total
	} else {
		extra = total - end
	}

	var buf bytes.Buffer
	buf.WriteString("=== Search results ===\n\n")
	for _, m := range matches[start:end] {
		fmt.Fprintf(&buf, "%s:%d: %s\n", m.path, m.lineNo, m.text)
	}
	if offset > 0 || extra > 0 {
		buf.WriteString(fmt.Sprintf("\nShowing matches %d–%d of %d%s.", start+1, end, total,
			func() string {
				if extra > 0 {
					return fmt.Sprintf(" (+%d more — increase limit/offset)", extra)
				}
				return ""
			}()))
	} else {
		buf.WriteString(fmt.Sprintf("\n\nFound %d matches.", total))
	}
	return buf.String()
}
