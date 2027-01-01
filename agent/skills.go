package agent

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// SkillsDirEnv overrides the user-level Ollama-owned skills directory. It is
	// the ONLY directory scanned for skills (see LoadDefaultSkills): no
	// cross-client ~/.agents/skills/ and no project-local .agents/.ollama
	// skill roots are ever loaded.
	SkillsDirEnv  = "OLLAMA_SKILLS"
	skillFilename = "SKILL.md"
	maxSkillBytes = 1 << 20

	bundledSkillCreatorName    = "skill-creator"
	bundledSkillCreatorContent = `---
name: skill-creator
description: Create or improve reusable skills. Use when the user wants a reusable skill, asks how to author SKILL.md, or needs help installing a skill.
---

# Create a skill

Create a focused, reusable instruction package. Treat a skill as guidance for the model, not as a way to gain new permissions or bypass safety controls.

## Choose the location

Create user skills beside this one. The skill directory shown in the loaded skill context is this skill's location; its parent is the user skill root. This bundled skill normally lives at ~/.ollama/skills/skill-creator, so new user skills normally go at ~/.ollama/skills/<skill-name>/SKILL.md.

Do not overwrite an existing skill without the user's approval. New and changed skills are discovered when the agent starts, so tell the user to begin a new agent session afterward.

## Follow the required shape

Use the directory name as the skill name. Use lowercase letters, numbers, and single hyphens only. Keep the name short and no longer than 64 characters.

Every skill needs a SKILL.md with YAML frontmatter followed by Markdown instructions:

~~~md
---
name: release-notes
description: Draft concise release notes from completed changes. Use when the user asks for a changelog, release notes, or GitHub release copy.
---

# Draft release notes

Write the workflow here.
~~~

Require a non-empty description that says both what the skill does and when to use it. Keep the body procedural and concise. Put detailed schemas, long examples, and variant-specific guidance in references/ only when the skill needs them.

Use scripts/ for repeatable or fragile operations that benefit from deterministic execution. Use assets/ for files that belong in generated output. Do not add README files, changelogs, or setup notes that do not help the model perform the task.

## Enable / disable with a 'disabled/' folder

Every skill must have a 'disabled/' subfolder inside its skill directory, e.g. '~/.ollama/skills/<skill-name>/disabled/'. Discovery loads only a 'SKILL.md' directly in the skill root; a 'SKILL.md' inside 'disabled/' is NOT loaded and the skill is excluded from the prompt. This is the switch: move the file, do not edit frontmatter or rename the skill.

- **Create a skill (enabled):** create '<skill-name>/SKILL.md' in the root and create the empty '<skill-name>/disabled/' folder alongside it.
- **Disable a skill:** move the root file into the subfolder: 'mv <skill-name>/SKILL.md <skill-name>/disabled/SKILL.md'. The skill disappears from the prompt on the next session; its scripts/ and other files stay in place.
- **Enable a skill again:** move it back: 'mv <skill-name>/disabled/SKILL.md <skill-name>/SKILL.md'. The skill is discovered again on the next session.
- Never keep an active 'SKILL.md' in both the root and 'disabled/' at the same time, and never use the misspelled 'disable/' (no trailing 'd') — only 'disabled/'.

## Create safely

1. Identify the repeated task, expected inputs, and useful output.
2. Choose the smallest name and description that reliably trigger the skill.
3. Create the folder and root 'SKILL.md', plus an empty 'disabled/' subfolder; add resources only when they remove real repeated work.
4. Re-read the completed file and verify its frontmatter, directory-name match, and relative resource paths.
5. Tell the user where it was created and that a new agent session will discover it.

Skills provide instructions only. They do not grant filesystem, network, shell, or approval privileges, and they do not make a tool available. Use only the tools that are actually available, follow their normal approval rules, and ask before actions that need user authorization.
`
)

var skillName = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// SkillsDir returns the canonical runtime-owned skill directory.
func SkillsDir() (string, error) {
	if path := strings.TrimSpace(os.Getenv(SkillsDirEnv)); path != "" {
		return filepath.Abs(path)
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "ollama", "skills"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ollama", "skills"), nil
}

// Skill is a validated, loadable instruction set. It never grants tool
// permissions; it is supplied to the model as ordinary tool-result content.
type Skill struct {
	Name         string
	Description  string
	Instructions string
	Path         string
}

func (s Skill) Content() string {
	var b strings.Builder
	fmt.Fprintf(&b, "<skill name=%q>\n%s\n", s.Name, strings.TrimSpace(s.Instructions))
	if s.Path != "" {
		dir := filepath.Dir(s.Path)
		fmt.Fprintf(&b, "Skill directory: %s\n", dir)
		b.WriteString("Relative paths in this skill are relative to the skill directory.\n")
	}
	if resources := s.resources(); len(resources) > 0 {
		b.WriteString("<skill_resources>\n")
		for _, r := range resources {
			fmt.Fprintf(&b, "  <file>%s</file>\n", r)
		}
		b.WriteString("</skill_resources>\n")
	}
	b.WriteString("</skill>")
	return b.String()
}

// resources lists bundled files one level deep under scripts/, references/,
// and assets/ without reading them, so the model can load them on demand.
func (s Skill) resources() []string {
	if s.Path == "" {
		return nil
	}
	dir := filepath.Dir(s.Path)
	var resources []string
	for _, sub := range []string{"scripts", "references", "assets"} {
		entries, err := os.ReadDir(filepath.Join(dir, sub))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			resources = append(resources, sub+"/"+e.Name())
		}
	}
	sort.Strings(resources)
	return resources
}

// SkillCatalog contains valid skills and diagnostics for ignored invalid
// entries, so one malformed skill cannot hide the rest.
type SkillCatalog struct {
	dir         string
	skills      map[string]Skill
	diagnostics []error
}

func DiscoverSkills(dir string) (*SkillCatalog, error) {
	dir, err := filepath.Abs(strings.TrimSpace(dir))
	if err != nil {
		return nil, err
	}
	catalog := &SkillCatalog{dir: dir, skills: make(map[string]Skill)}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return catalog, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read skills directory: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		// Follow symlinks so users can point at shared skill repositories.
		// The link name (not the target) is the canonical skill name.
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			catalog.diagnostics = append(catalog.diagnostics, fmt.Errorf("skill %q: %w", name, err))
			continue
		}
		if !info.IsDir() {
			continue
		}
		if !skillName.MatchString(name) {
			catalog.diagnostics = append(catalog.diagnostics, fmt.Errorf("invalid skill directory %q", name))
			continue
		}
		skill, err := parseSkill(filepath.Join(dir, name, skillFilename), name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			catalog.diagnostics = append(catalog.diagnostics, err)
			continue
		}
		catalog.skills[skill.Name] = skill
	}
	return catalog, nil
}

// LoadDefaultSkills discovers skills ONLY from the user Ollama skills dir
// (SkillsDir(), i.e. ~/.ollama/skills/ by default). No other roots are
// scanned: neither the cross-client ~/.agents/skills/ nor any project-local
// .agents/skills/ or .ollama/skills/. The projectDir parameter is kept for
// API compatibility but is ignored. Discovery is a session-start snapshot.
func LoadDefaultSkills(projectDir string) (*SkillCatalog, error) {
	roots, err := defaultSkillRoots(projectDir)
	if err != nil {
		return nil, err
	}
	catalog := &SkillCatalog{skills: make(map[string]Skill)}
	bundled, err := bundledSkillCreator()
	if err != nil {
		return nil, err
	}
	catalog.skills[bundled.Name] = bundled
	if err := installBundledSkillCreator(); err != nil {
		catalog.diagnostics = append(catalog.diagnostics, err)
	}
	for _, root := range roots {
		sub, err := DiscoverSkills(root.path)
		if err != nil {
			catalog.diagnostics = append(catalog.diagnostics, fmt.Errorf("discover skills in %s: %w", root.path, err))
			continue
		}
		catalog.diagnostics = append(catalog.diagnostics, sub.diagnostics...)
		for _, skill := range sub.skills {
			catalog.skills[skill.Name] = skill
		}
	}
	return catalog, nil
}

func bundledSkillCreator() (Skill, error) {
	skill, err := parseSkillContent("", bundledSkillCreatorName, bundledSkillCreatorContent)
	if err != nil {
		return Skill{}, fmt.Errorf("load bundled %s skill: %w", bundledSkillCreatorName, err)
	}
	return skill, nil
}

func installBundledSkillCreator() error {
	dir, err := SkillsDir()
	if err != nil {
		return fmt.Errorf("resolve bundled skill directory: %w", err)
	}
	path := filepath.Join(dir, bundledSkillCreatorName, skillFilename)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create bundled skill directory: %w", err)
	}
	contents, err := os.ReadFile(path)
	if err == nil && string(contents) == bundledSkillCreatorContent {
		return nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read bundled skill: %w", err)
	}
	if err := os.WriteFile(path, []byte(bundledSkillCreatorContent), 0o644); err != nil {
		return fmt.Errorf("write bundled skill: %w", err)
	}
	return nil
}

type skillRoot struct {
	path string
}

// SkillImportResult describes one import attempt. Failed skills do not prevent
// other valid skills in the same source root from being imported.
type SkillImportResult struct {
	Source      string
	SourceDir   string
	Destination string
	Imported    []string
	Existing    []string
	Failures    []SkillImportFailure
}

// SkillImportFailure identifies a source skill that was deliberately skipped.
// The destination is never changed for a failed skill.
type SkillImportFailure struct {
	Name string
	Err  error
}

// ImportSkills imports skills from a conventional coding-agent source into the
// canonical Ollama skills directory. Supported sources are codex, claude, and
// pi. Existing skills are left untouched: an identical directory is reported
// as existing, and a differing one is reported as a conflict.
func ImportSkills(source string) (SkillImportResult, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return SkillImportResult{}, fmt.Errorf("resolve home directory: %w", err)
	}

	destination, err := SkillsDir()
	if err != nil {
		return SkillImportResult{}, fmt.Errorf("resolve Ollama skills directory: %w", err)
	}
	return importSkillsFromRoots(source, conventionalSkillImportRoots(home), destination)
}

// RemoveSkill deletes the on-disk skill directory matching name from the only
// scanned skills directory (SkillsDir(), i.e. ~/.ollama/skills/ by default).
// It returns the removed directories. The bundled skill-creator is protected
// because every catalog load reinstalls it.
func RemoveSkill(projectDir string, name string) ([]string, error) {
	if !skillName.MatchString(name) {
		return nil, fmt.Errorf("invalid skill name %q", name)
	}
	if name == bundledSkillCreatorName {
		return nil, fmt.Errorf("%s is a bundled skill and cannot be removed; it is reinstalled on every load", name)
	}
	_ = projectDir // only SkillsDir() is scanned; projectDir is ignored
	userOllama, err := SkillsDir()
	if err != nil {
		return nil, fmt.Errorf("resolve skills directory: %w", err)
	}
	roots := []string{userOllama}
	var removed []string
	for _, root := range roots {
		dir := filepath.Join(root, name)
		fi, err := os.Stat(dir)
		if err != nil || !fi.IsDir() {
			continue
		}
		if err := os.RemoveAll(dir); err != nil {
			return removed, fmt.Errorf("remove %s: %w", dir, err)
		}
		removed = append(removed, dir)
	}
	if len(removed) == 0 {
		return nil, fmt.Errorf("skill %q not found in any scope", name)
	}
	return removed, nil
}

func conventionalSkillImportRoots(home string) map[string]string {
	return map[string]string{
		"codex":  filepath.Join(home, ".codex", "skills"),
		"claude": filepath.Join(home, ".claude", "skills"),
		"pi":     filepath.Join(home, ".pi", "agent", "skills"),
	}
}

func importSkillsFromRoots(source string, roots map[string]string, destination string) (SkillImportResult, error) {
	source = strings.ToLower(strings.TrimSpace(source))
	sourceDir, ok := roots[source]
	if !ok {
		return SkillImportResult{}, fmt.Errorf("unknown skill source %q", source)
	}
	return importSkillsFromDir(source, sourceDir, destination)
}

func importSkillsFromDir(source, sourceDir, destination string) (SkillImportResult, error) {
	result := SkillImportResult{Source: source, SourceDir: sourceDir, Destination: destination}
	info, err := os.Lstat(sourceDir)
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, fmt.Errorf("inspect %s skills directory: %w", source, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return result, fmt.Errorf("inspect %s skills directory: symlinks are not supported", source)
	}
	if !info.IsDir() {
		return result, fmt.Errorf("inspect %s skills directory: not a directory", source)
	}

	entries, err := os.ReadDir(sourceDir)
	if err != nil {
		return result, fmt.Errorf("read %s skills directory: %w", source, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(sourceDir, name)
		if entry.Type()&os.ModeSymlink != 0 {
			result.Failures = append(result.Failures, SkillImportFailure{Name: name, Err: errors.New("symlinked skill directories are not supported")})
			continue
		}
		info, err := entry.Info()
		if err != nil {
			result.Failures = append(result.Failures, SkillImportFailure{Name: name, Err: fmt.Errorf("inspect source: %w", err)})
			continue
		}
		if !info.IsDir() {
			continue
		}
		if !skillName.MatchString(name) {
			result.Failures = append(result.Failures, SkillImportFailure{Name: name, Err: errors.New("invalid skill directory name")})
			continue
		}
		if err := validateImportSkill(path, name); err != nil {
			result.Failures = append(result.Failures, SkillImportFailure{Name: name, Err: err})
			continue
		}

		state, err := importSkillDirectory(path, filepath.Join(destination, name))
		if err != nil {
			result.Failures = append(result.Failures, SkillImportFailure{Name: name, Err: err})
			continue
		}
		if state == skillImportExisting {
			result.Existing = append(result.Existing, name)
		} else {
			result.Imported = append(result.Imported, name)
		}
	}
	return result, nil
}

func validateImportSkill(dir, name string) error {
	manifest := filepath.Join(dir, skillFilename)
	info, err := os.Lstat(manifest)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", skillFilename, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular, non-symlinked file", skillFilename)
	}
	if _, err := parseSkill(manifest, name); err != nil {
		return err
	}
	return walkImportTree(dir, func(path string, entry fs.DirEntry, info fs.FileInfo) error {
		if info.IsDir() || path == dir {
			return nil
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("only regular files may be imported: %s", path)
		}
		file, err := os.Open(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		return file.Close()
	})
}

func walkImportTree(root string, visit func(string, fs.DirEntry, fs.FileInfo) error) error {
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe skill path %q", path)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks may not be imported: %s", path)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return visit(path, entry, info)
	})
}

type skillImportState int

const (
	skillImportCopied skillImportState = iota
	skillImportExisting
)

func importSkillDirectory(source, destination string) (skillImportState, error) {
	if info, err := os.Lstat(destination); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return 0, errors.New("destination exists but is not a regular directory")
		}
		same, err := sameImportTree(source, destination)
		if err != nil {
			return 0, fmt.Errorf("inspect existing destination: %w", err)
		}
		if same {
			return skillImportExisting, nil
		}
		return 0, errors.New("destination skill already exists with different contents")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("inspect destination: %w", err)
	}

	if err := ensureImportDestination(filepath.Dir(destination)); err != nil {
		return 0, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(destination), "."+filepath.Base(destination)+".import-")
	if err != nil {
		return 0, fmt.Errorf("create import staging directory: %w", err)
	}
	defer os.RemoveAll(stage)
	if err := copyImportTree(source, stage); err != nil {
		return 0, err
	}
	if _, err := os.Lstat(destination); err == nil {
		return 0, errors.New("destination skill was created during import")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return 0, fmt.Errorf("inspect destination before install: %w", err)
	}
	if err := os.Rename(stage, destination); err != nil {
		return 0, fmt.Errorf("install imported skill: %w", err)
	}
	return skillImportCopied, nil
}

func ensureImportDestination(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create Ollama skills directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect Ollama skills directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.New("Ollama skills directory must be a regular, non-symlinked directory")
	}
	return nil
}

func copyImportTree(source, destination string) error {
	return walkImportTree(source, func(path string, entry fs.DirEntry, info fs.FileInfo) error {
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		target := destination
		if rel != "." {
			target = filepath.Join(destination, rel)
		}
		if info.IsDir() {
			if rel == "." {
				return nil
			}
			return os.Mkdir(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("only regular files may be imported: %s", path)
		}
		return copyImportFile(path, target, info.Mode().Perm())
	})
}

func copyImportFile(source, destination string, mode fs.FileMode) error {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}
	defer in.Close()
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", destination, err)
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return fmt.Errorf("copy %s: %w", source, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("write %s: %w", destination, closeErr)
	}
	return nil
}

func sameImportTree(source, destination string) (bool, error) {
	seen := make(map[string]struct{})
	same := true
	err := walkImportTree(source, func(path string, entry fs.DirEntry, info fs.FileInfo) error {
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		seen[rel] = struct{}{}
		other := destination
		if rel != "." {
			other = filepath.Join(destination, rel)
		}
		otherInfo, err := os.Lstat(other)
		if errors.Is(err, fs.ErrNotExist) {
			same = false
			return nil
		}
		if err != nil {
			return err
		}
		if otherInfo.Mode()&os.ModeSymlink != 0 || otherInfo.IsDir() != info.IsDir() || (!info.IsDir() && !otherInfo.Mode().IsRegular()) {
			same = false
			return nil
		}
		if info.Mode().IsRegular() {
			equal, err := sameImportFile(path, other)
			if err != nil {
				return err
			}
			if !equal {
				same = false
			}
		}
		return nil
	})
	if err != nil || !same {
		return same, err
	}
	err = walkImportTree(destination, func(path string, entry fs.DirEntry, info fs.FileInfo) error {
		rel, err := filepath.Rel(destination, path)
		if err != nil {
			return err
		}
		if _, ok := seen[rel]; !ok {
			same = false
		}
		return nil
	})
	return same, err
}

func sameImportFile(first, second string) (bool, error) {
	a, err := os.Open(first)
	if err != nil {
		return false, err
	}
	defer a.Close()
	b, err := os.Open(second)
	if err != nil {
		return false, err
	}
	defer b.Close()

	left := make([]byte, 32*1024)
	right := make([]byte, len(left))
	for {
		n, errA := a.Read(left)
		m, errB := b.Read(right)
		if n != m || !bytes.Equal(left[:n], right[:m]) {
			return false, nil
		}
		if errA == io.EOF && errB == io.EOF {
			return true, nil
		}
		if errA != nil && errA != io.EOF {
			return false, errA
		}
		if errB != nil && errB != io.EOF {
			return false, errB
		}
		if errA == io.EOF || errB == io.EOF {
			return false, nil
		}
	}
}

// defaultSkillRoots returns the single scanned skills directory:
// SkillsDir() only (default ~/.ollama/skills/). projectDir is ignored —
// ~/.agents/skills/ and project-local skill roots are never loaded.
// Non-existent directories are scanned harmlessly (DiscoverSkills skips them).
func defaultSkillRoots(projectDir string) ([]skillRoot, error) {
	_ = projectDir
	userOllama, err := SkillsDir()
	if err != nil {
		return nil, err
	}
	return []skillRoot{{path: userOllama}}, nil
}

func (c *SkillCatalog) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

func (c *SkillCatalog) List() []Skill {
	if c == nil {
		return nil
	}
	list := make([]Skill, 0, len(c.skills))
	for _, skill := range c.skills {
		list = append(list, skill)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func (c *SkillCatalog) Diagnostics() []error {
	if c == nil {
		return nil
	}
	return append([]error(nil), c.diagnostics...)
}

// ExcludeNames removes skills whose names are reserved by a caller. It returns
// the excluded names in sorted order.
func (c *SkillCatalog) ExcludeNames(names []string) []string {
	if c == nil {
		return nil
	}
	reserved := make(map[string]struct{}, len(names))
	for _, name := range names {
		name = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(name)), "/")
		if name != "" {
			reserved[name] = struct{}{}
		}
	}
	var excluded []string
	for name := range c.skills {
		if _, ok := reserved[name]; !ok {
			continue
		}
		delete(c.skills, name)
		excluded = append(excluded, name)
	}
	sort.Strings(excluded)
	return excluded
}

func (c *SkillCatalog) Load(name string) (Skill, error) {
	name = strings.TrimSpace(name)
	if !skillName.MatchString(name) {
		return Skill{}, fmt.Errorf("invalid skill name %q", name)
	}
	if c == nil {
		return Skill{}, errors.New("skills are unavailable")
	}
	skill, ok := c.skills[name]
	if !ok {
		return Skill{}, fmt.Errorf("skill %q not found in %s", name, c.dir)
	}
	return skill, nil
}

// SystemContext advertises the catalog without expanding full instructions in
// every request. The skill call is the explicit loading boundary.
func (c *SkillCatalog) SystemContext() string {
	list := c.List()
	if len(list) == 0 {
		return ""
	}
	lines := []string{"<available_skills>"}
	for _, skill := range list {
		description := skill.Description
		if description == "" {
			description = "No description provided."
		}
		lines = append(lines, fmt.Sprintf("- %s: %s", skill.Name, description))
	}
	lines = append(lines, "</available_skills>")
	// [2026-12-13] убрана директива «Load a matching skill...» по просьбе пользователя —
	// она форсировала загрузку скилла перед каждым шагом; каталог <available_skills> остаётся.
	return strings.Join(lines, "\n")
}

func parseSkill(path, directoryName string) (Skill, error) {
	// Stat (not Lstat) so a symlinked SKILL.md resolves to its target file.
	info, err := os.Stat(path)
	if err != nil {
		return Skill{}, err
	}
	if !info.Mode().IsRegular() {
		return Skill{}, fmt.Errorf("skill %q: %s is not a regular file", directoryName, skillFilename)
	}
	if info.Size() > maxSkillBytes {
		return Skill{}, fmt.Errorf("skill %q: %s exceeds %d bytes", directoryName, skillFilename, maxSkillBytes)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Skill{}, fmt.Errorf("read skill %q: %w", directoryName, err)
	}
	return parseSkillContent(path, directoryName, string(data))
}

func parseSkillContent(path, directoryName, input string) (Skill, error) {
	instructions := strings.TrimSpace(input)
	if instructions == "" {
		return Skill{}, fmt.Errorf("skill %q: %s is empty", directoryName, skillFilename)
	}
	if !strings.HasPrefix(instructions, "---\n") && !strings.HasPrefix(instructions, "---\r\n") {
		return Skill{}, fmt.Errorf("skill %q: missing YAML front matter", directoryName)
	}
	metadata, body, err := skillFrontMatter(instructions)
	if err != nil {
		return Skill{}, fmt.Errorf("skill %q: %w", directoryName, err)
	}
	if metadata.Name == "" {
		return Skill{}, fmt.Errorf("skill %q: front matter requires name", directoryName)
	}
	if metadata.Description == "" {
		return Skill{}, fmt.Errorf("skill %q: front matter requires description", directoryName)
	}
	if !skillName.MatchString(metadata.Name) {
		return Skill{}, fmt.Errorf("skill %q: invalid front matter name %q", directoryName, metadata.Name)
	}
	if metadata.Name != directoryName {
		return Skill{}, fmt.Errorf("skill %q: front matter name %q must match directory name", directoryName, metadata.Name)
	}
	skill := Skill{Name: metadata.Name, Description: metadata.Description, Path: path}
	instructions = body
	if strings.TrimSpace(instructions) == "" {
		return Skill{}, fmt.Errorf("skill %q: instructions are empty", directoryName)
	}
	skill.Instructions = strings.TrimSpace(instructions)
	return skill, nil
}

type skillFrontMatterMetadata struct {
	Name        string         `yaml:"name"`
	Description string         `yaml:"description"`
	Metadata    map[string]any `yaml:"metadata"`
}

func skillFrontMatter(input string) (skillFrontMatterMetadata, string, error) {
	input = strings.ReplaceAll(input, "\r\n", "\n")
	lines := strings.Split(input, "\n")
	if len(lines) < 3 || lines[0] != "---" {
		return skillFrontMatterMetadata{}, "", errors.New("invalid front matter")
	}
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" {
			front := strings.Join(lines[1:i], "\n")
			var metadata skillFrontMatterMetadata
			if err := yaml.Unmarshal([]byte(front), &metadata); err != nil {
				// Lenient fallback (fork): a plain (unquoted) scalar containing
				// ": " is not valid YAML — e.g. description: Do X: Y — but it is
				// common in hand-written skills. Quote top-level scalar values
				// once and retry, so such skills load instead of being dropped
				// with "mapping values are not allowed in this context".
				if retry, ok := quotePlainScalars(front); ok {
					if err2 := yaml.Unmarshal([]byte(retry), &metadata); err2 == nil {
						metadata.Name = strings.TrimSpace(metadata.Name)
						metadata.Description = strings.TrimSpace(metadata.Description)
						return metadata, strings.Join(lines[i+1:], "\n"), nil
					}
				}
				return skillFrontMatterMetadata{}, "", fmt.Errorf("parse YAML front matter: %w", err)
			}
			metadata.Name = strings.TrimSpace(metadata.Name)
			metadata.Description = strings.TrimSpace(metadata.Description)
			return metadata, strings.Join(lines[i+1:], "\n"), nil
		}
	}
	return skillFrontMatterMetadata{}, "", errors.New("front matter is not closed")
}

// quotePlainScalars double-quotes the value of each top-level "key: value"
// line whose value is a plain scalar containing ': ' (or a leading ':') and
// is not already quoted. Indented (nested) lines, list items, and
// 'key:' with no value are left untouched, so structured metadata
// (maps/lists) still parses as YAML.
func quotePlainScalars(front string) (string, bool) {
	lines := strings.Split(front, "\n")
	changed := false
	for i, line := range lines {
		if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		idx := strings.Index(line, ":")
		if idx < 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		if key == "" || strings.Contains(key, " ") {
			continue
		}
		// Only rewrite lines of the form "key: <value>" (space after colon).
		if idx+1 >= len(line) || line[idx+1] != ' ' {
			continue
		}
		value := strings.TrimSpace(line[idx+1:])
		if value == "" || strings.HasPrefix(value, "\"") || strings.HasPrefix(value, "'") ||
			strings.HasPrefix(value, "[") || strings.HasPrefix(value, "{") || strings.HasPrefix(value, "|") || strings.HasPrefix(value, ">") {
			continue
		}
		if !strings.Contains(value, ": ") && !strings.HasPrefix(value, ":") {
			continue
		}
		lines[i] = fmt.Sprintf("%s: %q", key, value)
		changed = true
	}
	if !changed {
		return "", false
	}
	return strings.Join(lines, "\n"), true
}
