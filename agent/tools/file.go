package tools

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/ollama/ollama/agent"
	"github.com/ollama/ollama/api"
)

const (
	maxReadBytes = 200000
)

type Read struct{}

func (r *Read) Name() string {
	return "read"
}

func (r *Read) Description() string {
	return "Read a text file from the current working directory."
}

func (r *Read) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "File path (relative, absolute, or with ~).",
	})
	props.Set("start", api.ToolProperty{
		Type:        api.PropertyType{"integer"},
		Description: "Optional 1-based line to start from.",
	})
	props.Set("end", api.ToolProperty{
		Type:        api.PropertyType{"integer"},
		Description: "Optional inclusive end line.",
	})
	return api.ToolFunction{
		Name:        r.Name(),
		Description: r.Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"path"},
		},
	}
}

func (r *Read) RequiresApproval(map[string]any) bool {
	return true
}

func (r *Read) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	// TODO: use shared agent.RequiredStringArg / agent.OptionalIntArg for args (see agent package cleanup plan).
	path, ok := args["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return agent.ToolResult{}, fmt.Errorf("path parameter is required")
	}

	absPath, err := normalizeToolPath(toolCtx.WorkingDir, path)
	if err != nil {
		return agent.ToolResult{}, err
	}

	file, info, err := openRegularFile(absPath)
	if err != nil {
		return agent.ToolResult{}, err
	}
	defer file.Close()

	selection, err := readSelectionFromArgs(args)
	if err != nil {
		return agent.ToolResult{}, err
	}
	if !selection.enabled && info.Size() > maxReadBytes {
		return agent.ToolResult{}, fmt.Errorf("%s is too large to read (%d bytes)", path, info.Size())
	}

	select {
	case <-ctx.Done():
		return agent.ToolResult{}, ctx.Err()
	default:
	}

	var content string
	if selection.enabled {
		content, err = readLineSelection(file, selection)
	} else {
		var contentBytes []byte
		contentBytes, err = readAllWithinLimit(file, maxReadBytes)
		content = string(contentBytes)
	}
	if err != nil {
		return agent.ToolResult{}, err
	}
	return agent.ToolResult{Content: content}, nil
}

type Edit struct{}

func (e *Edit) Name() string {
	return "edit"
}

func (e *Edit) Description() string {
	return "Edit a file by text replacement. Call shape: {\"path\": \"f.go\", \"edits\": [{\"old_text\": \"exact text that already exists\", \"new_text\": \"replacement\"}]}. " +
		"Every edit is matched against the ORIGINAL file, so each old_text must be unique and edits must not overlap. " +
		"To ADD text without removing anything, set \"insert_after\" or \"insert_before\" to true (or \"mode\": \"insert_after\") inside the edit: old_text is then the anchor line and new_text is inserted as whole line(s) next to it. " +
		"All failing edits are reported together; the file stays unchanged unless on_error=\"apply\". " +
		"An entry without old_text is an error, and an ambiguous old_text is reported with line numbers and surrounding context. " +
		"Use dry_run=true to validate without writing."
}

func (e *Edit) Schema() api.ToolFunction {
	editProps := api.NewToolPropertiesMap()
	editProps.Set("old_text", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Exact text to replace.",
	})
	editProps.Set("new_text", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Replacement text, or the text to add when the edit is an insertion.",
	})
	editProps.Set("insert_after", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Insert new_text as line(s) after the old_text anchor instead of replacing it.",
	})
	editProps.Set("insert_before", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Insert new_text as line(s) before the old_text anchor instead of replacing it.",
	})

	props := api.NewToolPropertiesMap()
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "File path (relative, absolute, or with ~).",
	})
	props.Set("edits", api.ToolProperty{
		Type: api.PropertyType{"array"},
		Items: api.ToolProperty{
			Type:       api.PropertyType{"object"},
			Properties: editProps,
			Required:   []string{"old_text", "new_text"},
		},
		Description: "Edits matched against the original file. Each old_text must be unique; keep it minimal. If no exact match exists, indentation and trailing whitespace are ignored, and a unique match is still applied. Add insert_after/insert_before to append text next to the anchor instead of replacing it.",
	})
	props.Set("on_error", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Enum:        []any{"abort", "apply"},
		Description: "abort (default): any failing edit leaves the file untouched. apply: write the edits that matched and report the failures in the result.",
	})
	props.Set("replace_all", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Replace every occurrence (single edit only).",
	})
	props.Set("dry_run", api.ToolProperty{
		Type:        api.PropertyType{"boolean"},
		Description: "Validate the edits and show where they would apply without modifying the file.",
	})
	return api.ToolFunction{
		Name:        e.Name(),
		Description: e.Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"path", "edits"},
		},
	}
}

func (e *Edit) RequiresApproval(map[string]any) bool {
	return true
}

func (e *Edit) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	result, err := e.execute(ctx, toolCtx, args)
	return result, err
}

func (e *Edit) execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (result agent.ToolResult, err error) {
	// TODO: use shared agent.RequiredStringArg / agent.OptionalBoolArg for args (see agent package cleanup plan).
	path, _ := args["path"].(string)
	var stats editRunStats
	defer func() {
		dryRun, _ := args["dry_run"].(bool)
		recordEditMetric(toolCtx, path, stats, dryRun, err)
	}()

	if strings.TrimSpace(path) == "" {
		return agent.ToolResult{}, withCode(editCodePathRequired, fmt.Errorf("path parameter is required"))
	}

	edits, replaceAll, err := parseEditArgs(args)
	if err != nil {
		return agent.ToolResult{}, err
	}
	stats.edits = len(edits)
	for _, edit := range edits {
		if edit.Mode != editModeReplace {
			stats.inserts++
		}
	}

	dryRun := false
	if v, ok := args["dry_run"].(bool); ok {
		dryRun = v
	}
	// on_error="apply" writes the edits that matched and reports the
	// failures alongside, instead of discarding the whole batch.
	applyPartial := false
	if v, ok := args["on_error"].(string); ok && strings.EqualFold(strings.TrimSpace(v), "apply") {
		applyPartial = true
	}

	absPath, err := normalizeToolPath(toolCtx.WorkingDir, path)
	if err != nil {
		return agent.ToolResult{}, withCode(editCodeIO, err)
	}

	if err := rejectFinalSymlink(absPath); err != nil {
		return agent.ToolResult{}, withCode(editCodeIO, err)
	}

	file, info, err := openRegularFile(absPath)
	if err != nil {
		return agent.ToolResult{}, withCode(editCodeIO, err)
	}
	if info.Size() > maxReadBytes {
		file.Close()
		return agent.ToolResult{}, withCode(editCodeTooLarge, fmt.Errorf("%s is too large to edit (%d bytes)", path, info.Size()))
	}

	select {
	case <-ctx.Done():
		file.Close()
		return agent.ToolResult{}, withCode(editCodeCanceled, ctx.Err())
	default:
	}

	contentBytes, err := readAllWithinLimit(file, maxReadBytes)
	if closeErr := file.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		return agent.ToolResult{}, err
	}
	content := string(contentBytes)

	var updated string
	replacements := 0
	var matched []editMatch
	autoFixed := make(map[int]bool) // edit indexes recovered via whitespace auto-fix
	var validationErrors []string
	var failureCodes []string
	if replaceAll {
		spans, _ := locateEditSpans(content, edits[0].OldText)
		if len(spans) == 0 {
			return agent.ToolResult{}, withCode(editCodeNotFound, editNotFoundError(path, 0, 1, content, edits[0].OldText))
		}
		replacements = len(spans)
		stats.applied = len(spans)
		matched = make([]editMatch, 0, len(spans))
		for _, span := range spans {
			matched = append(matched, editMatch{editIndex: 0, offset: span.offset, length: span.length, newText: edits[0].NewText})
		}
	} else {
		// Every edit is matched against the original file content rather
		// than the output of earlier edits, so each edit must match exactly
		// once and edits must target disjoint regions.
		// Validate every edit against the original content first and collect
		// ALL failures before reporting: the file is left untouched until each
		// edit matches exactly once, so a single call gives the agent the full
		// picture of what needs fixing (no one-failure-per-call loop).
		matched = make([]editMatch, 0, len(edits))
		for i, edit := range edits {
			offset, length, count, whitespace := locateEdit(content, edit.OldText)
			autoFixCount := -1 // >=0: fuzzy fix matched this many times (ambiguity check)
			if count == 0 {
				// Auto-fix: when the closest region differs only in per-line
				// leading/trailing whitespace AND matches uniquely, retry with
				// the file's exact text instead of bouncing an error back.
				if diag := diagnoseFuzzyEdit(content, edit.OldText, fuzzyFixThresholdPct); diag.fix != "" && diag.whitespaceFix {
					fOffset, fLength, fCount, _ := locateEdit(content, diag.fix)
					autoFixCount = fCount
					if fCount == 1 {
						offset, length, count, whitespace = fOffset, fLength, 1, true
						autoFixed[i] = true
					}
				}
			}
			if autoFixCount > 1 {
				validationErrors = append(validationErrors, editAmbiguousError(path, i, len(edits), autoFixCount, matchStartLines(content, edits[i].OldText), matchContexts(content, edits[i].OldText)).Error())
				failureCodes = append(failureCodes, editCodeAmbiguous)
				continue
			}
			if count == 0 {
				validationErrors = append(validationErrors, editNotFoundError(path, i, len(edits), content, edit.OldText).Error())
				failureCodes = append(failureCodes, editCodeNotFound)
				continue
			}
			if count > 1 {
				validationErrors = append(validationErrors, editAmbiguousError(path, i, len(edits), count, matchStartLines(content, edit.OldText), matchContexts(content, edit.OldText)).Error())
				failureCodes = append(failureCodes, editCodeAmbiguous)
				continue
			}
			offset, length, newText := applyInsertMode(content, offset, length, edit)
			matched = append(matched, editMatch{
				editIndex:  i,
				offset:     offset,
				length:     length,
				newText:    newText,
				whitespace: whitespace,
			})
			replacements++
		}

		stats.failed = len(validationErrors)
		stats.code = primaryCode(failureCodes)
		if len(validationErrors) > 0 && !applyPartial {
			return agent.ToolResult{}, withCode(primaryCode(failureCodes), fmt.Errorf("validation failed for %d of %d edits (file unchanged):\n- %s\nUse on_error=\"apply\" to write the matching edits anyway, or fix old_text and retry.", len(validationErrors), len(edits), strings.Join(validationErrors, "\n- ")))
		}
		if len(matched) == 0 {
			return agent.ToolResult{}, withCode(primaryCode(failureCodes), fmt.Errorf("validation failed for %d of %d edits (file unchanged):\n- %s", len(validationErrors), len(edits), strings.Join(validationErrors, "\n- ")))
		}

		slices.SortFunc(matched, func(a, b editMatch) int { return cmp.Compare(a.offset, b.offset) })
		for i := 1; i < len(matched); i++ {
			prev, cur := matched[i-1], matched[i]
			if prev.offset+prev.length > cur.offset {
				return agent.ToolResult{}, withCode(editCodeOverlap, fmt.Errorf("edits[%d] and edits[%d] overlap in %s; merge them into one edit or target disjoint text", prev.editIndex, cur.editIndex, path))
			}
		}
	}

	// Apply from the end of the file backwards so earlier offsets stay valid.
	updated = content
	for i := len(matched) - 1; i >= 0; i-- {
		m := matched[i]
		updated = updated[:m.offset] + m.newText + updated[m.offset+m.length:]
	}

	if updated == content {
		return agent.ToolResult{}, withCode(editCodeNoChange, fmt.Errorf("edit produced no changes in %s; replacement text is identical to the original", path))
	}
	if len(updated) > maxReadBytes {
		return agent.ToolResult{}, withCode(editCodeTooLarge, fmt.Errorf("edited content is too large (%d bytes)", len(updated)))
	}

	if dryRun {
		var parts []string
		if replaceAll {
			parts = append(parts, fmt.Sprintf("replace_all would apply %d replacement(s)", replacements))
		} else {
			for _, m := range matched {
				switch edits[m.editIndex].Mode {
				case editModeInsertAfter, editModeInsertBefore:
					parts = append(parts, fmt.Sprintf("edits[%d] %s line %d", m.editIndex, insertModeVerb(edits[m.editIndex].Mode), lineAt(content, m.offset)))
				default:
					parts = append(parts, fmt.Sprintf("edits[%d] at lines %d–%d", m.editIndex, lineAt(content, m.offset), lineAt(content, m.offset+m.length)))
				}
			}
		}
		if len(validationErrors) > 0 {
			parts = append(parts, fmt.Sprintf("%d edit(s) would fail:\n- %s", len(validationErrors), strings.Join(validationErrors, "\n- ")))
		}
		return agent.ToolResult{Content: fmt.Sprintf("Dry run OK for %s (file unchanged): %s.", path, strings.Join(parts, "; "))}, nil
	}

	if err := writeFileAtomic(absPath, []byte(updated), info.Mode().Perm()); err != nil {
		return agent.ToolResult{}, withCode(editCodeIO, err)
	}

	// Report what actually happened, including softened matches, inserted
	// blocks and any failures that were skipped under on_error="apply".
	if !replaceAll {
		stats.applied = len(matched)
	}
	var notes []string
	for _, m := range matched {
		if autoFixed[m.editIndex] {
			stats.whitespace = true
			notes = append(notes, fmt.Sprintf("edits[%d] old_text differed only in indentation; applied with the file's exact whitespace (at line %d)", m.editIndex, lineAt(content, m.offset)))
		} else if m.whitespace {
			stats.whitespace = true
			notes = append(notes, fmt.Sprintf("edits[%d] matched after ignoring indentation/trailing whitespace (at line %d)", m.editIndex, lineAt(content, m.offset)))
		}
		if mode := edits[m.editIndex].Mode; mode != editModeReplace {
			notes = append(notes, fmt.Sprintf("edits[%d] inserted %s line %d: %q", m.editIndex, strings.TrimPrefix(mode, "insert_"), anchorLine(content, m), firstLineSummary(edits[m.editIndex].NewText)))
		}
	}
	msg := fmt.Sprintf("Updated %s (%d edit%s, %d replacement%s).", path, len(edits), plural(len(edits)), replacements, plural(replacements))
	if len(validationErrors) > 0 {
		msg = fmt.Sprintf("Updated %s (%d of %d edit%s applied, %d replacement%s).", path, len(matched), len(edits), plural(len(edits)), replacements, plural(replacements))
		msg += fmt.Sprintf("\n%d edit(s) were skipped:\n- %s", len(validationErrors), strings.Join(validationErrors, "\n- "))
	}
	if len(notes) > 0 {
		msg += "\nNote: " + strings.Join(notes, "; ")
	}
	return agent.ToolResult{Content: msg}, nil
}

type Write struct{}

func (w *Write) Name() string {
	return "write"
}

func (w *Write) Description() string {
	return "Create or overwrite a file with the given content."
}

func (w *Write) Schema() api.ToolFunction {
	props := api.NewToolPropertiesMap()
	props.Set("path", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "File path (relative, absolute, or with ~).",
	})
	props.Set("content", api.ToolProperty{
		Type:        api.PropertyType{"string"},
		Description: "Full file content.",
	})
	return api.ToolFunction{
		Name:        w.Name(),
		Description: w.Description(),
		Parameters: api.ToolFunctionParameters{
			Type:       "object",
			Properties: props,
			Required:   []string{"path", "content"},
		},
	}
}

func (w *Write) RequiresApproval(map[string]any) bool {
	return true
}

func (w *Write) Execute(ctx context.Context, toolCtx agent.ToolContext, args map[string]any) (agent.ToolResult, error) {
	path, ok := args["path"].(string)
	if !ok || strings.TrimSpace(path) == "" {
		return agent.ToolResult{}, fmt.Errorf("path parameter is required")
	}
	content, ok := args["content"].(string)
	if !ok {
		return agent.ToolResult{}, fmt.Errorf("content parameter is required")
	}

	absPath, err := normalizeToolPath(toolCtx.WorkingDir, path)
	if err != nil {
		return agent.ToolResult{}, err
	}

	select {
	case <-ctx.Done():
		return agent.ToolResult{}, ctx.Err()
	default:
	}

	perm := os.FileMode(0o644)
	if info, err := os.Lstat(absPath); err == nil {
		perm = info.Mode().Perm()
	} else if !os.IsNotExist(err) {
		return agent.ToolResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return agent.ToolResult{}, err
	}
	if err := writeFileAtomic(absPath, []byte(content), perm); err != nil {
		return agent.ToolResult{}, err
	}
	return agent.ToolResult{Content: fmt.Sprintf("Wrote %s (%d bytes).", path, len(content))}, nil
}

// editReplacement is one targeted replacement within an edit call.
type editReplacement struct {
	// OldText is the text to find: the text being replaced, or the anchor
	// that decides where insertion happens.
	OldText string
	NewText string
	// Mode is editModeReplace (default), editModeInsertAfter or
	// editModeInsertBefore. Insert modes keep OldText as a locating anchor
	// and add NewText on its own line(s) instead of replacing it.
	Mode string
}

const (
	editModeReplace      = ""
	editModeInsertAfter  = "insert_after"
	editModeInsertBefore = "insert_before"
)

// editMatch locates one editReplacement within the original file content.
type editMatch struct {
	editIndex int
	offset    int
	length    int
	newText   string
	// whitespace indicates the match was found only after ignoring
	// per-line indentation and trailing whitespace.
	whitespace bool
}

// parseEditArgs normalizes edit arguments from a tool call into a list of
// replacements. It accepts the `edits` array form and tolerates legacy
// top-level old_text/new_text args as well as stringified JSON, mirroring
// the pi coding agent's argument handling.
func parseEditArgs(args map[string]any) ([]editReplacement, bool, error) {
	replaceAll, _ := args["replace_all"].(bool)

	var edits []editReplacement
	if raw, ok := args["edits"]; ok {
		parsed, err := parseEditArray(raw)
		if err != nil {
			return nil, false, err
		}
		edits = parsed
	}

	// Fold a legacy top-level old_text/new_text pair into edits.
	if oldText, ok := args["old_text"].(string); ok {
		newText, ok := args["new_text"].(string)
		if !ok {
			return nil, false, withCode(editCodeMissingOldText, fmt.Errorf("new_text parameter is required"))
		}
		mode, _ := editInsertMode(args)
		edits = append(edits, editReplacement{OldText: oldText, NewText: newText, Mode: mode})
	}

	if len(edits) == 0 {
		return nil, false, withCode(editCodeBadShape, fmt.Errorf("edits parameter is required"))
	}
	for i, edit := range edits {
		if edit.OldText == "" {
			if len(edits) == 1 {
				return nil, false, withCode(editCodeMissingOldText, fmt.Errorf("old_text parameter is required"))
			}
			return nil, false, withCode(editCodeMissingOldText, fmt.Errorf("edits[%d].old_text must not be empty", i))
		}
	}
	if replaceAll && len(edits) != 1 {
		return nil, false, withCode(editCodeConflict, fmt.Errorf("replace_all only applies to a single edit"))
	}
	if replaceAll && edits[0].Mode != editModeReplace {
		return nil, false, withCode(editCodeConflict, fmt.Errorf("replace_all cannot be combined with %s; use separate edits", edits[0].Mode))
	}
	return edits, replaceAll, nil
}

func parseEditArray(raw any) ([]editReplacement, error) {
	if s, ok := raw.(string); ok {
		// Some models serialize array arguments as a JSON string.
		if err := json.Unmarshal([]byte(s), &raw); err != nil {
			return nil, withCode(editCodeBadShape, fmt.Errorf("edits must be an array of {old_text, new_text} objects"))
		}
	}
	// A single object is a common slip; treat it as a one-element array.
	if entry, ok := raw.(map[string]any); ok {
		raw = []any{entry}
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, withCode(editCodeBadShape, fmt.Errorf("edits must be an array of {old_text, new_text} objects, got %T", raw))
	}

	edits := make([]editReplacement, 0, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return nil, withCode(editCodeBadShape, fmt.Errorf("edits[%d] must be an object with old_text and new_text", i))
		}
		oldText, oldOK := editTextArg(entry, "old_text", "oldText", "old_string", "oldString", "old", "find", "search")
		newText, newOK := editTextArg(entry, "new_text", "newText", "new_string", "newString", "new", "replace", "replacement")
		// Insertion is a mode of the same edit: old_text anchors the position,
		// new_text is added next to it instead of replacing it.
		mode, modeOK := editInsertMode(entry)
		if modeOK && !newOK {
			return nil, withCode(editCodeBadShape, fmt.Errorf("edits[%d] has %s but no new_text (keys received: %s); new_text is the text to insert", i, mode, sortedKeys(entry)))
		}
		switch {
		case !oldOK && newOK:
			return nil, withCode(editCodeMissingOldText, fmt.Errorf("edits[%d] has new_text but no old_text (keys received: %s); old_text is the existing file text being replaced — to insert, put a neighbouring existing line in old_text and the addition in new_text with \"insert_after\": \"insert_after\"", i, sortedKeys(entry)))
		case oldOK && !newOK:
			return nil, withCode(editCodeBadShape, fmt.Errorf("edits[%d] has old_text but no new_text (keys received: %s); send \"new_text\": \"\" to delete the match", i, sortedKeys(entry)))
		case !oldOK && !newOK:
			return nil, withCode(editCodeBadShape, fmt.Errorf("edits[%d] must be an object with old_text and new_text (keys received: %s)", i, sortedKeys(entry)))
		}
		edits = append(edits, editReplacement{OldText: oldText, NewText: newText, Mode: mode})
	}
	return edits, nil
}

// editInsertMode reads the optional insertion mode of one edit. Models spell
// it either as a boolean flag (insert_after/insert_before: true) or as a
// string mode ("mode": "insert_after"), so both are accepted.
func editInsertMode(entry map[string]any) (string, bool) {
	if value, ok := entry["mode"].(string); ok {
		mode := strings.ToLower(strings.TrimSpace(value))
		switch {
		case strings.Contains(mode, "after"), strings.Contains(mode, "below"), strings.Contains(mode, "append"):
			return editModeInsertAfter, true
		case strings.Contains(mode, "before"), strings.Contains(mode, "above"), strings.Contains(mode, "prepend"):
			return editModeInsertBefore, true
		}
	}
	after := editBoolArg(entry, "insert_after", "insertAfter", "add_below")
	before := editBoolArg(entry, "insert_before", "insertBefore", "add_above")
	switch {
	case after && !before:
		return editModeInsertAfter, true
	case before && !after:
		return editModeInsertBefore, true
	}
	return editModeReplace, false
}

// editBoolArg reports whether any of the given keys is set to true.
func editBoolArg(entry map[string]any, keys ...string) bool {
	for _, key := range keys {
		if value, ok := entry[key].(bool); ok && value {
			return true
		}
	}
	return false
}

// locateEdit finds oldText in content. It first tries an exact byte match; if
// that finds nothing, it retries line by line ignoring indentation and
// trailing whitespace, which is what usually differs when an agent copies text
// from a summary instead of from the file itself. It returns the number of
// candidate matches so callers can still demand uniqueness.
func locateEdit(content, oldText string) (offset, length, count int, whitespace bool) {
	spans, softened := locateEditSpans(content, oldText)
	if len(spans) == 0 {
		return 0, 0, 0, false
	}
	return spans[0].offset, spans[0].length, len(spans), softened
}

// editSpan is a located match inside the original file content.
type editSpan struct {
	offset int
	length int
}

// locateEditSpans returns every match of oldText, preferring exact byte
// matches and falling back to whitespace-insensitive matching. The second
// return value reports whether the fallback was used.
func locateEditSpans(content, oldText string) ([]editSpan, bool) {
	if oldText == "" {
		return nil, false
	}
	var spans []editSpan
	for offset := 0; offset <= len(content); {
		index := strings.Index(content[offset:], oldText)
		if index < 0 {
			break
		}
		at := offset + index
		spans = append(spans, editSpan{offset: at, length: len(oldText)})
		offset = at + len(oldText)
	}
	if len(spans) > 0 {
		return spans, false
	}
	return trimMatchSpans(content, oldText), true
}

// trimMatchSpans is the whitespace-insensitive counterpart of locateEditSpans.
func trimMatchSpans(content, oldText string) []editSpan {
	if strings.TrimSpace(oldText) == "" {
		return nil
	}
	wantLines := strings.Split(strings.TrimSuffix(oldText, "\n"), "\n")
	lines := strings.SplitAfter(content, "\n")
	if len(lines) < len(wantLines) {
		return nil
	}
	starts := make([]int, len(lines))
	pos := 0
	for i, line := range lines {
		starts[i] = pos
		pos += len(line)
	}
	keepNewline := strings.HasSuffix(oldText, "\n")
	var spans []editSpan
	for i := 0; i+len(wantLines) <= len(lines); i++ {
		same := true
		for j := range wantLines {
			if strings.TrimSpace(lines[i+j]) != strings.TrimSpace(wantLines[j]) {
				same = false
				break
			}
		}
		if !same {
			continue
		}
		last := lines[i+len(wantLines)-1]
		if !keepNewline {
			last = strings.TrimSuffix(last, "\n")
		}
		start := starts[i]
		spans = append(spans, editSpan{offset: start, length: starts[i+len(wantLines)-1] + len(last) - start})
	}
	return spans
}

// applyInsertMode turns an insert_after/insert_before edit into an equivalent
// range on the original content. Insertion has no dedicated code path: it
// becomes a zero-length replacement at the right spot, so offsets, overlap
// checks and the reverse-apply loop stay unchanged.
//
// Insertion is line-oriented: insert_after adds the block right after the line
// that contains the anchor's end, insert_before right before the line that
// contains the anchor's start. The block inherits that line's indentation
// unless it already brings its own.
func applyInsertMode(content string, offset, length int, edit editReplacement) (int, int, string) {
	if edit.Mode == editModeReplace {
		return offset, length, edit.NewText
	}
	eol := detectEOL(content)
	block := normalizeEOL(indentLike(lineAtOffset(content, offset), ensureTrailingNewline(edit.NewText)), eol)
	switch edit.Mode {
	case editModeInsertAfter:
		lineEnd := endOfLine(content, offset+length)
		// The anchor may be the last line of the file with no trailing newline.
		if lineEnd > 0 && content[lineEnd-1] != '\n' {
			block = eol + block
		}
		return lineEnd, 0, block
	case editModeInsertBefore:
		return startOfLine(content, offset), 0, block
	}
	return offset, length, edit.NewText
}

// detectEOL reports the line ending style used by the file.
func detectEOL(content string) string {
	if strings.Contains(content, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

// normalizeEOL rewrites every line break in text to the given style.
func normalizeEOL(text, eol string) string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	return strings.ReplaceAll(text, "\n", eol)
}

// startOfLine returns the offset of the first byte of the line holding pos.
func startOfLine(content string, pos int) int {
	if index := strings.LastIndex(content[:pos], "\n"); index >= 0 {
		return index + 1
	}
	return 0
}

// endOfLine returns the offset just past the newline of the line holding pos.
func endOfLine(content string, pos int) int {
	if index := strings.Index(content[pos:], "\n"); index >= 0 {
		return pos + index + 1
	}
	return len(content)
}

// lineAtOffset returns the full text of the line holding pos, without the
// trailing newline.
func lineAtOffset(content string, pos int) string {
	return strings.TrimRight(content[startOfLine(content, pos):endOfLine(content, pos)], "\r\n")
}

// anchorLine reports the line an insertion was anchored to: for insert_before
// that is the insertion point itself, for insert_after the line just above it.
func anchorLine(content string, m editMatch) int {
	if m.length > 0 {
		return lineAt(content, m.offset)
	}
	if m.offset == 0 {
		return 1
	}
	return lineAt(content, startOfLine(content, m.offset-1))
}

// insertModeVerb describes where an edit applies, for human-readable reports.
func insertModeVerb(mode string) string {
	switch mode {
	case editModeInsertAfter:
		return "would insert after"
	case editModeInsertBefore:
		return "would insert before"
	}
	return "replaces line"
}

// ensureTrailingNewline makes sure an inserted block ends its own line.
func ensureTrailingNewline(text string) string {
	if text == "" || strings.HasSuffix(text, "\n") {
		return text
	}
	if strings.HasSuffix(text, "\r") {
		return text + "\n"
	}
	return text + "\n"
}

// indentLike prefixes every line of text with the indentation of anchorLine,
// unless that line is already indented itself.
func indentLike(anchorLine, text string) string {
	indent := leadingIndent(anchorLine)
	if indent == "" || strings.TrimSpace(text) == "" {
		return text
	}
	lines := strings.SplitAfter(text, "\n")
	var b strings.Builder
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			b.WriteString(line)
			continue
		}
		if leadingIndent(line) == "" {
			b.WriteString(indent)
		}
		b.WriteString(line)
	}
	return b.String()
}

// leadingIndent returns the spaces/tabs that start the first non-empty line.
func leadingIndent(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		return line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	}
	return ""
}

// sortedKeys formats the keys of a tool argument object for error messages so
// the agent can see what it actually sent.
func sortedKeys(m map[string]any) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

// editTextArg reads the first present string key, tolerating both snake_case
// and camelCase spellings that models emit.
func editTextArg(entry map[string]any, keys ...string) (string, bool) {
	for _, key := range keys {
		if value, ok := entry[key].(string); ok {
			return value, true
		}
	}
	return "", false
}

// editNotFoundError builds the "old_text not found" error for an edit, with a
// fuzzy hint about where the closest match is when one exists.
func editNotFoundError(path string, editIndex, totalEdits int, content, oldText string) error {
	subject := "old_text"
	if totalEdits > 1 {
		subject = fmt.Sprintf("edits[%d].old_text", editIndex)
	}
	msg := subject + " was not found in " + path
	diag := diagnoseFuzzyEdit(content, oldText, fuzzyFixThresholdPct)
	if diag.fix != "" && diag.whitespaceFix {
		// The only difference is per-line whitespace: suggest the exact text.
		msg += fmt.Sprintf("; whitespace-only mismatch — retry with this exact old_text:\n%s", indentRunes(diag.fix, 2))
	} else if diag.hint != "" {
		msg += "; " + diag.hint
	}
	return fmt.Errorf("%s", msg)
}

// fuzzyFixThresholdPct is the minimum similarity (percent) at which a near
// match that differs only in whitespace is offered as an auto-fix.
const fuzzyFixThresholdPct = 90

// fuzzyEditResult is the outcome of locating oldText with diagnostics: an
// optional whitespace-only fix that makes the edit applicable as-is, plus a
// human hint when even that fails.
type fuzzyEditResult struct {
	fix           string // non-empty: replace old_text with this exact text to succeed
	hint          string // human-readable "closest match" diagnostic ("" if none)
	whitespaceFix bool   // fix differs from oldText only in whitespace
}

// diagnoseFuzzyEdit analyses a failed exact/trim match of oldText against
// content. Priority:
//  1. If some window is >= threshold similar and differs ONLY by trailing or
//     leading whitespace per line, return it as an auto-fixable replacement —
//     callers can retry the edit verbatim (fix) without re-reading the file.
//  2. Otherwise return a hint pointing at the closest region and first diff.
func diagnoseFuzzyEdit(content, oldText string, threshold int) fuzzyEditResult {
	wantLines := strings.Split(strings.TrimSuffix(oldText, "\n"), "\n")
	haveLines := strings.Split(strings.TrimSuffix(content, "\n"), "\n")
	n := len(wantLines)
	if n == 0 || len(haveLines) < n {
		return fuzzyEditResult{}
	}
	wantStr := strings.Join(wantLines, "\n")

	const maxCells = 400_000 // Levenshtein cells budget for the whole search
	var ops int
	bestIdx, bestDist := -1, math.MaxInt
	for i := 0; i+n <= len(haveLines); i++ {
		window := strings.Join(haveLines[i:i+n], "\n")
		d := levDistance(wantStr, window, bestDist-1, maxCells, &ops)
		if d < bestDist {
			bestDist = d
			bestIdx = i
			if bestDist == 0 {
				break
			}
		}
	}
	if bestIdx < 0 {
		return fuzzyEditResult{}
	}
	window := strings.Join(haveLines[bestIdx:bestIdx+n], "\n")
	maxLen := max(len([]rune(wantStr)), len([]rune(window)))
	if maxLen == 0 || bestDist >= maxLen {
		return fuzzyEditResult{}
	}
	pct := (100 * (maxLen - bestDist)) / maxLen

	// Case 1: whitespace-only mismatch -> offer the file's exact lines. The
	// similarity threshold does not apply here: a pure indentation/trailing-space
	// drift is safe to auto-fix regardless of how short or repetitive the block is,
	// and uniqueness is enforced by the caller (locateEdit must match exactly once).
	if onlyWhitespaceDiffers(wantLines, haveLines[bestIdx:bestIdx+n]) {
		return fuzzyEditResult{fix: window, whitespaceFix: true}
	}
	if pct < 50 { // not close enough to be useful as a hint
		return fuzzyEditResult{}
	}

	// Case 2: locate first divergence for the hint.
	for j := 0; j < n; j++ {
		wl, hl := wantLines[j], haveLines[bestIdx+j]
		if wl == hl {
			continue
		}
		rw, rh := []rune(wl), []rune(hl)
		k := 0
		for k < len(rw) && k < len(rh) && rw[k] == rh[k] {
			k++
		}
		exp := "<end of text>"
		if k < len(rw) {
			exp = fmt.Sprintf("%q", truncRunes(string(rw[k:]), 50))
		}
		got := "<end of text>"
		if k < len(rh) {
			got = fmt.Sprintf("%q", truncRunes(string(rh[k:]), 50))
		}
		return fuzzyEditResult{hint: fmt.Sprintf("closest match starts at line %d (%d%% similar); first difference near file line %d: expected %s, found %s",
			bestIdx+1, pct, bestIdx+j+1, exp, got)}
	}
	return fuzzyEditResult{}
}

// onlyWhitespaceDiffers reports whether two equal-length line slices differ
// solely in leading/trailing whitespace on every line.
func onlyWhitespaceDiffers(want, have []string) bool {
	if len(want) != len(have) {
		return false
	}
	for i := range want {
		if strings.TrimSpace(want[i]) == strings.TrimSpace(have[i]) && want[i] == have[i] {
			continue // identical line: fine
		}
		if strings.TrimSpace(want[i]) != strings.TrimSpace(have[i]) {
			return false
		}
	}
	return true
}

// levDistance computes Levenshtein distance between a and b (code points)
// using two-row DP with early termination: if any row's minimum exceeds limit,
// the true distance is known to be > limit, so it returns limit+1 without
// finishing. ops accumulates work; once *ops passes budget it also returns an
// upper bound that can never improve on the caller's best candidate.
func levDistance(a, b string, limit int, budget int, ops *int) int {
	ra := []rune(a)
	rb := []rune(b)
	if len(ra)-len(rb) > limit || len(rb)-len(ra) > limit { // distance >= length difference
		return limit + 1
	}
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	cur := make([]int, len(rb)+1)
	for i := 1; i <= len(ra); i++ {
		*ops += len(rb) + 1
		if *ops > budget {
			return limit + 1
		}
		cur[0] = i
		minV := cur[0]
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			v := min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			cur[j] = v
			if v < minV {
				minV = v
			}
		}
		if minV > limit {
			return limit + 1
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

// truncRunes limits s to n code points, appending an ellipsis when truncated.
func lineAt(content string, offset int) int {
	return strings.Count(content[:offset], "\n") + 1
}

// indentRunes prefixes every line of s with n spaces (for error messages).
func indentRunes(s string, n int) string {
	pad := strings.Repeat(" ", n)
	return pad + strings.ReplaceAll(strings.TrimSuffix(s, "\n"), "\n", "\n"+pad)
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func editAmbiguousError(path string, editIndex, totalEdits, occurrences int, lines []int, contexts []string) error {
	where := ""
	if len(lines) > 0 {
		parts := make([]string, 0, len(lines))
		for _, line := range lines {
			parts = append(parts, strconv.Itoa(line))
		}
		where = fmt.Sprintf(" (lines %s)", strings.Join(parts, ", "))
	}
	var err error
	if totalEdits == 1 {
		err = fmt.Errorf("old_text matched %d times in %s%s; set replace_all to true to replace every match, or add surrounding lines to pick one", occurrences, path, where)
	} else {
		err = fmt.Errorf("edits[%d].old_text matched %d times in %s%s; each edit must match exactly once, so provide more surrounding context", editIndex, occurrences, path, where)
	}
	if len(contexts) == 0 {
		return err
	}
	// Show what each occurrence looks like with neighbouring lines, so the
	// agent can extend old_text in one step instead of guessing and retrying.
	return fmt.Errorf("%w\nEach match with context (extend old_text with one of these neighbouring lines):\n%s", err, strings.Join(contexts, "\n"))
}

// matchContexts renders a short excerpt around every occurrence of oldText so
// an ambiguous match can be disambiguated without re-reading the file.
func matchContexts(content, oldText string) []string {
	spans, _ := locateEditSpans(content, oldText)
	if len(spans) == 0 {
		return nil
	}
	lines := strings.Split(content, "\n")
	if n := len(lines); n > 1 && lines[n-1] == "" {
		// Drop the empty element created by the file's final newline.
		lines = lines[:n-1]
	}
	starts := make([]int, len(lines))
	pos := 0
	for i, line := range lines {
		starts[i] = pos
		pos += len(line) + 1
	}
	const (
		contextLines = 3
		maxContexts  = 3
	)
	var out []string
	for _, span := range spans {
		if len(out) == maxContexts {
			break
		}
		startLine := lineIndexAt(starts, len(lines), span.offset)
		endLine := lineIndexAt(starts, len(lines), span.offset+span.length)
		from := max(0, startLine-contextLines)
		to := min(len(lines)-1, endLine+contextLines)
		var b strings.Builder
		b.WriteString(fmt.Sprintf("  line %d:\n", startLine+1))
		for i := from; i <= to; i++ {
			marker := "    "
			if i >= startLine && i <= endLine {
				marker = "  > "
			}
			b.WriteString(fmt.Sprintf("%s%4d | %s\n", marker, i+1, strings.TrimRight(lines[i], "\r")))
		}
		out = append(out, strings.TrimRight(b.String(), "\n"))
	}
	if len(spans) > len(out) {
		out = append(out, fmt.Sprintf("  …and %d more match(es)", len(spans)-len(out)))
	}
	return out
}

// lineIndexAt returns the index of the line containing the byte offset.
func lineIndexAt(starts []int, lineCount, offset int) int {
	index := sort.SearchInts(starts, offset+1) - 1
	if index < 0 {
		return 0
	}
	if index >= lineCount {
		return lineCount - 1
	}
	return index
}

// firstLineSummary shortens new_text for a one-line report.
func firstLineSummary(text string) string {
	line := strings.SplitN(strings.TrimSpace(text), "\n", 2)[0]
	return truncRunes(line, 60)
}

// matchStartLines returns the 1-based start line of every occurrence of a
// located edit, capped so a pathological match set cannot flood the message.
func matchStartLines(content, oldText string) []int {
	var lines []int
	const maxLines = 8
	for offset := 0; offset <= len(content) && len(lines) < maxLines; {
		index := strings.Index(content[offset:], oldText)
		if index < 0 {
			break
		}
		at := offset + index
		lines = append(lines, lineAt(content, at))
		offset = at + len(oldText)
		if len(oldText) == 0 {
			break
		}
	}
	return lines
}

// normalizeToolPath resolves a tool-supplied path to a clean absolute path:
// trims whitespace, expands a leading "~" to the home directory, resolves
// relative paths against the working directory, and cleans the result. Any
// absolute path (including ../ that escapes the working directory) is
// accepted as-is.
func normalizeToolPath(workingDir, path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("path parameter is required")
	}
	if path == "~" || strings.HasPrefix(path, "~"+string(os.PathSeparator)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(path) {
		base, err := workingDirAbs(workingDir)
		if err != nil {
			return "", err
		}
		path = filepath.Join(base, path)
	}
	return filepath.Clean(path), nil
}

// openRegularFile opens an absolute, cleaned path for reading. Symlinks are
// rejected so callers operate on the real target file directly.
func openRegularFile(abs string) (*os.File, os.FileInfo, error) {
	info, err := os.Lstat(abs)
	if err != nil {
		if h := pathNotFoundHint(abs); os.IsNotExist(err) && h != "" {
			err = errors.Join(err, fmt.Errorf("hint: %s", h))
		}
		return nil, nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, fmt.Errorf("%s is a symlink; read the target file directly", abs)
	}
	if err := rejectNonRegularFile(abs, info); err != nil {
		return nil, nil, err
	}
	file, err := os.Open(abs)
	if err != nil {
		return nil, nil, err
	}
	info, err = file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if err := rejectNonRegularFile(abs, info); err != nil {
		file.Close()
		return nil, nil, err
	}
	return file, info, nil
}

// nameSimilarity returns the Levenshtein similarity ratio [0..1] of two names.
func nameSimilarity(a, b string) float64 {
	maxLen := max(len([]rune(a)), len([]rune(b)))
	if maxLen == 0 {
		return 1
	}
	d := levDistance(a, b, math.MaxInt, 10_000, new(int))
	return 1 - float64(d)/float64(maxLen)
}

// pathNotFoundHint builds a "did you mean" hint for a missing path: it finds
// the deepest existing ancestor directory, suggests similarly named entries
// (similarity >= 70%), and lists that directory's subdirectories so the model
// can see what actually exists. Returns "" when there is nothing useful to say.
func pathNotFoundHint(requested string) string {
	dir := filepath.Dir(requested)
	for !isDir(dir) { // walk up until an existing ancestor (or root)
		parent := filepath.Dir(dir)
		if parent == dir {
			return "" // reached the filesystem root without finding a directory
		}
		dir = parent
	}

	rel, err := filepath.Rel(dir, requested)
	if err != nil || rel == "." {
		return ""
	}
	firstMissing := strings.Split(rel, string(os.PathSeparator))[0]

	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}

	type cand struct {
		name  string
		ratio float64
	}
	var cands []cand
	var subs []string
	dirCount := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			dirCount++
			if len(subs) < 8 {
				subs = append(subs, name)
			}
		}
		if r := nameSimilarity(firstMissing, name); r >= 0.7 && name != firstMissing {
			cands = append(cands, cand{name, r})
		}
	}

	var parts []string
	if len(cands) > 0 {
		slices.SortFunc(cands, func(a, b cand) int { return cmp.Compare(b.ratio, a.ratio) })
		if len(cands) > 3 {
			cands = cands[:3]
		}
		quoted := make([]string, len(cands))
		for i, c := range cands {
			quoted[i] = fmt.Sprintf("%q", c.name)
		}
		parts = append(parts, "did you mean "+strings.Join(quoted, ", ")+"?")
	}
	if dirCount > 0 { // subdirs listed even with no similar names: renames are the common case
		more := ""
		if dirCount > len(subs) {
			more = fmt.Sprintf(", … (+%d more)", dirCount-len(subs))
		}
		parts = append(parts, fmt.Sprintf("subdirectories in %s: %s%s", dir, strings.Join(subs, ", "), more))
	}
	return strings.Join(parts, "; ")
}

func rejectNonRegularFile(path string, info os.FileInfo) error {
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", path)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

// writeFileAtomic writes data to the absolute, cleaned path via a temporary
// file in the same directory.
func writeFileAtomic(abs string, data []byte, perm os.FileMode) error {
	info, err := os.Lstat(abs)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; edit the target file directly", abs)
	}

	parent, name := filepath.Split(abs)
	tmpBase := fmt.Sprintf(".%s.ollama-tmp-%d", name, os.Getpid())
	for i := 0; ; i++ {
		candidateName := tmpBase
		if i > 0 {
			candidateName = fmt.Sprintf("%s-%d", tmpBase, i)
		}
		candidate := filepath.Join(parent, candidateName)
		file, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := file.Chmod(perm); err != nil {
			closeErr := file.Close()
			_ = os.Remove(candidate)
			if closeErr != nil {
				return closeErr
			}
			return err
		}
		writeErr := writeAllAndSync(file, data)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			_ = os.Remove(candidate)
			if writeErr != nil {
				return writeErr
			}
			return closeErr
		}
		return os.Rename(candidate, abs)
	}
}

func rejectFinalSymlink(abs string) error {
	info, err := os.Lstat(abs)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink; edit the target file directly", abs)
	}
	return nil
}

func writeAllAndSync(file *os.File, data []byte) error {
	if _, err := file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}

func readAllWithinLimit(reader io.Reader, limit int) ([]byte, error) {
	if limit < 0 {
		limit = 0
	}
	content, err := io.ReadAll(io.LimitReader(reader, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(content) > limit {
		return nil, fmt.Errorf("content is too large (%d byte limit)", limit)
	}
	return content, nil
}

func workingDirAbs(workingDir string) (string, error) {
	base := workingDir
	if base == "" {
		var err error
		base, err = os.Getwd()
		if err != nil {
			return "", err
		}
	}
	return canonicalPath(base)
}

func canonicalPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err == nil {
		return resolved, nil
	}
	return abs, nil
}

type readSelection struct {
	enabled bool
	start   int
	end     int
}

func readSelectionFromArgs(args map[string]any) (readSelection, error) {
	selection := readSelection{start: 1}

	if start, ok, err := intReadArg(args, "start"); err != nil {
		return readSelection{}, err
	} else if ok {
		selection.enabled = true
		selection.start = start
	}
	if end, ok, err := intReadArg(args, "end"); err != nil {
		return readSelection{}, err
	} else if ok {
		selection.enabled = true
		selection.end = end
	}

	if !selection.enabled {
		return selection, nil
	}
	if selection.start < 1 {
		return readSelection{}, fmt.Errorf("start must be greater than 0")
	}
	if selection.end > 0 && selection.end < selection.start {
		return readSelection{}, fmt.Errorf("end must be greater than or equal to start")
	}
	return selection, nil
}

func readLineSelection(file *os.File, selection readSelection) (string, error) {
	reader := bufio.NewReader(file)
	var b strings.Builder
	for lineNo := 1; ; {
		line, err := reader.ReadSlice('\n')
		if lineNo >= selection.start && (selection.end == 0 || lineNo <= selection.end) {
			if b.Len()+len(line) > maxReadBytes {
				return "", fmt.Errorf("selected content is too large (%d byte limit)", maxReadBytes)
			}
			b.Write(line)
		}
		if err != nil {
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF {
				break
			}
			return "", err
		}
		if selection.end > 0 && lineNo >= selection.end {
			break
		}
		lineNo++
	}
	return b.String(), nil
}

func intReadArg(args map[string]any, key string) (int, bool, error) {
	value, ok := args[key]
	if !ok {
		return 0, false, nil
	}
	switch v := value.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		if v != float64(int(v)) {
			return 0, true, fmt.Errorf("%s must be a whole number", key)
		}
		return int(v), true, nil
	case string:
		v = strings.TrimSpace(v)
		if v == "" {
			return 0, false, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			return 0, true, fmt.Errorf("%s must be a whole number", key)
		}
		return n, true, nil
	default:
		return 0, true, fmt.Errorf("%s must be a whole number", key)
	}
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}
