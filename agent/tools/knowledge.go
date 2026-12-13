package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
	"github.com/ollama/ollama/envconfig"
	knowledge "github.com/ollama/ollama/internal/knowledge"
)

// KnowledgeSearch is the MEMORY search tool: RAG over ~/.ollama/knowledge/,
// where long-term memory notes are stored. The name says "memory" on purpose:
// models kept grepping raw files instead of using it (the indexed catalog was
// invisible behind the generic "knowledge" wording).
//
// Tool description (what the model sees):
//
//   - "Search your long-term MEMORY: past tasks, decisions, diagnoses, how
//     things were reproduced and rolled back. Use BEFORE grepping memory
//     files by hand — this searches the indexed catalog."
type KnowledgeSearch struct{}

func (KnowledgeSearch) Name() string { return "memory_search" }

func (KnowledgeSearch) Description() string {
	return "Search your long-term MEMORY notes (~/.ollama/knowledge/) for past work: what was done, how to reproduce or roll it back. Use this instead of grep/rg over memory files — the catalog is indexed." 
}

func (KnowledgeSearch) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("query", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "What to search for in your memory notes.",
	})
	props.Set("max_results", api.ToolProperty{
		Type: api.PropertyType{"integer"},
		Description: fmt.Sprintf(
			"How many fragments to return (1-%d). Default %d. Raise it for broad queries "+
				"when 3-6 hits look truncated; keep the default for narrow ones.",
			knowledge.MaxSearchLimit, knowledge.DefaultMaxChunks),
	})
	return api.ToolFunction{
		Name:        "memory_search",
		Description: (KnowledgeSearch{}).Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"query"},
		},
	}
}

func (KnowledgeSearch) Execute(_ context.Context, _ agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	query, _ := args["query"].(string)
	if strings.TrimSpace(query) == "" {
		return agent.ToolResult{Content: "Error: query is empty"}, nil
	}

	dir, err := knowledge.Dir()
	if err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: cannot open knowledge base: %v", err)}, nil
	}

	res, note, err := searchKnowledge(dir, query, resolveMaxResults(args))
	if err != nil {
		return agent.ToolResult{Content: fmt.Sprintf("Error: knowledge search failed: %v", err)}, nil
	}
	content := ""
	if note != "" {
		content = note + "\n\n"
	}
	content += res
	return agent.ToolResult{Content: content}, nil
}

// resolveMaxResults parses the optional max_results argument, clamps it to
// [1, knowledge.MaxSearchLimit] and falls back to DefaultMaxChunks when the
// model passed nothing or garbage.
func resolveMaxResults(args map[string]any) int {
	switch v := args["max_results"].(type) {
	case float64:
		n := int(v)
		if n < 1 {
			n = knowledge.DefaultMaxChunks
		}
		if n > knowledge.MaxSearchLimit {
			n = knowledge.MaxSearchLimit
		}
		return n
	case int:
		if v < 1 || v > knowledge.MaxSearchLimit {
			return knowledge.DefaultMaxChunks
		}
		return v
	default:
		return knowledge.DefaultMaxChunks
	}
}

// searchKnowledge runs a BM25 lookup over the knowledge base, transparently
// reindexing first when the index lags behind files on disk (lazy reindex).
//
// Future: replace the single `knowledge.Search` call with a hybrid path that
// also queries a local embedding model (via /api/embed) and merges BM25 +
// vector results. The merge/rerank logic will live in internal/knowledge.
// knowledgeAutoIndexEnabled reports whether the search tool should re-index the
// knowledge base before each query. Controlled by OLLAMA_KNOWLEDGE_AUTOINDEX:
// default ON; set 0|no|off|false to skip indexing and reuse the existing index.
func knowledgeAutoIndexEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(envconfig.Var("OLLAMA_KNOWLEDGE_AUTOINDEX"))) {
	case "0", "no", "off", "false":
		return false
	}
	return true
}

func searchKnowledge(dir string, query string, maxResults int) (content string, note string, err error) {
	if knowledgeAutoIndexEnabled() {
		st, err := knowledge.IndexStatus(dir)
		if err != nil {
			return "", "", fmt.Errorf("check index status: %w", err)
		}
		if st.Files == 0 && st.Chunks == 0 {
			return "Knowledge base is empty. Place .txt/.md files in ~/.ollama/knowledge/ and re-run the search.", "", nil
		}
		// Index first so results always reflect current files on disk.
		if _, err := knowledge.Index(dir); err != nil {
			return "", "", fmt.Errorf("index: %w", err)
		}
		note = "Knowledge base indexed."
	} else {
		st, err := knowledge.IndexStatus(dir)
		if err == nil && st.Chunks == 0 && st.Files > 0 {
			return "No index available and OLLAMA_KNOWLEDGE_AUTOINDEX is off — enable auto-indexing (or set it back on) to build the index, then re-run.", "", nil
		}
	}

	// Overfetch for the adjacent-duplicate dedup below: collapsed hits must
	// not silently shrink the final list under maxResults.
	overfetch := maxResults * 3
	results, err := knowledge.Search(dir, query, overfetch)
	if err != nil {
		return "", note, fmt.Errorf("search: %w", err)
	}
	if len(results) == 0 {
		return "No relevant results found in the knowledge base for this query.", note, nil
	}

	var b strings.Builder
	// Deduplicate adjacent chunks from the same file: keep only the best hit,
	// then trim to maxResults so an explicit request is honoured exactly.
	kept, hidden := 0, 0
	fileCache := map[string][]byte{}
	for i := range results {
		r := &results[i]
		if kept >= maxResults {
			break
		}
		if kept > 0 && r.Path == results[i-1].Path && r.Offset-results[i-1].Offset < 4000 {
			hidden++
			continue
		}
		abs := filepath.Join(dir, r.Path)
		startL, endL := lineRange(fileCache, abs, r.Offset, r.Content)
		if kept > 0 {
			b.WriteString("\n")
		}
		heading := ""
		if r.Heading != "" {
			heading = " § " + r.Heading
		}
		dateStr := ""
		if !r.MTime.IsZero() {
			dateStr = " · updated " + r.MTime.Format("2006-01-02 15:04")
		}
		fmt.Fprintf(&b, "--- Source: %s%s (lines %d-%d)%s ---\n%s", abs, heading, startL, endL, dateStr, r.Content)
		kept++
	}
	head := fmt.Sprintf("Found %d relevant fragment(s) (max_results=%d):\n\n", kept, maxResults)
	if hidden > 0 {
		head = fmt.Sprintf("Found %d relevant fragment(s), max_results=%d (%d adjacent duplicate(s) omitted; raise max_results for more depth):\n\n", kept, maxResults, hidden)
	}
	return head + b.String(), note, nil
}

// lineRange converts a chunk's byte offset into an inclusive 1-based line
// range (startLine-endLine) so the agent can fetch it directly with the read
// tool: `read <absPath> start=startLine end=endLine`. The file is read once per
// unique path and cached for the duration of one search call.
func lineRange(cache map[string][]byte, abs string, offset int, content string) (int, int) {
	var data []byte
	if b, ok := cache[abs]; ok {
		data = b
	} else if b, err := os.ReadFile(abs); err == nil {
		cache[abs] = b
		data = b
	}
	n := len(data)
	if offset > n {
		offset = n
	}
	startLine := strings.Count(string(data[:offset]), "\n") + 1
	endLine := startLine + strings.Count(content, "\n")
	if endLine < startLine {
		endLine = startLine
	}
	return startLine, endLine
}
