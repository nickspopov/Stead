// Package skills discovers trusted, owner-managed Agent Skills. Discovery never
// imports Python or installs dependencies; callers choose when to execute code.
package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Config paths are skill collection directories, not individual skill folders.
// Later paths win: AgentHome/skills, ProjectPaths, then ConfigPaths.
type Config struct {
	AgentHome    string
	ProjectPaths []string
	ConfigPaths  []string
}

// Skill origins. OriginProject marks the collection discovered from the
// conversation's Git work tree; the other two come from owner configuration.
const (
	OriginShared     = "shared"
	OriginConfigured = "configured"
	OriginProject    = "project"
)

// ProjectSkillsDir is the project-local collection relative to the Git top level.
const ProjectSkillsDir = ".agents/skills"

type root struct {
	path   string
	origin string
}

type Manager struct {
	managed string
	roots   []root
	mu      *sync.Mutex
}

type Warning struct {
	Path    string `json:"path"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

var ErrModelInvocationDisabled = errors.New("skills: model invocation is disabled")

type Skill struct {
	DisableModelInvocation bool          `json:"disable_model_invocation,omitempty"`
	Name                   string        `json:"name"`
	Description            string        `json:"description"`
	Directory              string        `json:"directory"`
	Path                   string        `json:"path"`
	Type                   string        `json:"type"`
	Origin                 string        `json:"origin"`
	PythonImport           string        `json:"python_import,omitempty"`
	Python                 *PythonModule `json:"python,omitempty"`
}

// PythonModule is a validated source-layout contract, not an import result.
// Manifest is returned for explicit dependency review/install by the owner.
type PythonModule struct {
	Name         string `json:"name"`
	ImportName   string `json:"import_name"`
	Directory    string `json:"directory"`
	SourceDir    string `json:"source_dir"`
	InitPath     string `json:"init_path"`
	ManifestPath string `json:"manifest_path"`
	Manifest     string `json:"manifest"`
}

type Catalog struct {
	Skills   []Skill   `json:"skills"`
	Warnings []Warning `json:"warnings"`
}

var namePattern = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var importPattern = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// New creates only the private shared skills directory. Explicit extra roots
// are read-only to this manager. It never searches ambient home/project paths.
func New(cfg Config) (*Manager, error) {
	if strings.TrimSpace(cfg.AgentHome) == "" {
		return nil, errors.New("skills: AgentHome is required")
	}
	home, err := filepath.Abs(cfg.AgentHome)
	if err != nil {
		return nil, err
	}
	managed := filepath.Join(home, "skills")
	if err := privateDirectory(managed); err != nil {
		return nil, err
	}
	m := &Manager{managed: managed, roots: []root{{managed, OriginShared}}, mu: &sync.Mutex{}}
	for _, path := range append(append([]string{}, cfg.ProjectPaths...), cfg.ConfigPaths...) {
		if strings.TrimSpace(path) == "" {
			return nil, errors.New("skills: empty collection path")
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		m.roots = append(m.roots, root{absolute, OriginConfigured})
	}
	return m, nil
}

// ProjectRoot returns the nearest directory at or above cwd that contains
// .git (a directory or a worktree file), or "" outside a Git work tree.
func ProjectRoot(cwd string) string {
	if cwd == "" {
		return ""
	}
	dir, err := filepath.Abs(cwd)
	if err != nil {
		return ""
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

// ForProject returns a view that also discovers projectRoot/.agents/skills at
// the lowest precedence, so owner skills are never shadowed by repository
// files. Writes still go only to the shared managed directory. An empty
// projectRoot returns m unchanged.
func (m *Manager) ForProject(projectRoot string) *Manager {
	if projectRoot == "" {
		return m
	}
	view := *m
	view.roots = append([]root{{filepath.Join(projectRoot, ProjectSkillsDir), OriginProject}}, m.roots...)
	return &view
}

func validName(name string) bool {
	return len(name) > 0 && len(name) <= 64 && namePattern.MatchString(name)
}

func privateDirectory(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("skills: managed directory must not be a symlink or file: %s", path)
	}
	if info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("skills: managed directory must be private (0700): %s", path)
	}
	return nil
}

func warning(path, code, message string) Warning {
	return Warning{Path: path, Code: code, Message: message}
}

// Discover rereads all files on every call. A malformed higher-precedence
// candidate does not suppress a valid lower-precedence skill.
func (m *Manager) Discover() (Catalog, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.discover()
}

func (m *Manager) discover() (Catalog, error) {
	catalog := Catalog{Skills: []Skill{}, Warnings: []Warning{}}
	active := map[string]Skill{}
	for _, r := range m.roots {
		root := r.path
		info, err := os.Lstat(root)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			catalog.Warnings = append(catalog.Warnings, warning(root, "unreadable-root", err.Error()))
			continue
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			catalog.Warnings = append(catalog.Warnings, warning(root, "invalid-root", "collection must be a directory, not a symlink"))
			continue
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			catalog.Warnings = append(catalog.Warnings, warning(root, "unreadable-root", err.Error()))
			continue
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			dir := filepath.Join(root, entry.Name())
			if entry.Type()&os.ModeSymlink != 0 {
				catalog.Warnings = append(catalog.Warnings, warning(dir, "symlink", "symlink skill directories are not loaded"))
				continue
			}
			if !entry.IsDir() {
				continue
			}
			content, err := readFile(dir, "SKILL.md")
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				catalog.Warnings = append(catalog.Warnings, warning(dir, "unreadable-skill", err.Error()))
				continue
			}
			skill, warnings, err := parse(dir, string(content))
			catalog.Warnings = append(catalog.Warnings, warnings...)
			if err != nil {
				catalog.Warnings = append(catalog.Warnings, warning(dir, "invalid-frontmatter", err.Error()))
				continue
			}
			skill.Origin = r.origin
			if r.origin == OriginProject {
				if _, err := readFile(dir, "pyproject.toml"); err == nil {
					catalog.Warnings = append(catalog.Warnings, warning(skill.Path, "project-python-disabled", "Python packages in project-local skills are never loaded; add the collection to projectSkillPaths to trust it; using markdown only"))
				}
			} else {
				module, moduleWarnings := pythonModule(skill)
				catalog.Warnings = append(catalog.Warnings, moduleWarnings...)
				if module != nil {
					skill.Type = "python"
					skill.PythonImport = module.ImportName
					skill.Python = module
				}
			}
			if previous, ok := active[skill.Name]; ok {
				if previous.Directory == skill.Directory {
					continue
				}
				catalog.Warnings = append(catalog.Warnings, warning(skill.Path, "collision", fmt.Sprintf("%s shadows %s", skill.Directory, previous.Directory)))
			}
			active[skill.Name] = skill
		}
	}
	for _, skill := range active {
		catalog.Skills = append(catalog.Skills, skill)
	}
	sort.Slice(catalog.Skills, func(i, j int) bool { return catalog.Skills[i].Name < catalog.Skills[j].Name })
	return catalog, nil
}

func parse(dir, content string) (Skill, []Warning, error) {
	skill := Skill{Directory: dir, Path: filepath.Join(dir, "SKILL.md"), Type: "markdown"}
	var warnings []Warning
	if !utf8.ValidString(content) {
		return skill, warnings, errors.New("SKILL.md must be UTF-8")
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != "---" {
		return skill, warnings, errors.New("SKILL.md must start with YAML frontmatter")
	}
	end := -1
	for i := 1; i < len(lines); i++ {
		if lines[i] == "---" || lines[i] == "..." {
			end = i
			break
		}
	}
	if end < 0 {
		return skill, warnings, errors.New("unterminated YAML frontmatter")
	}
	var fields map[string]any
	decoder := yaml.NewDecoder(strings.NewReader(strings.Join(lines[1:end], "\n")))
	if err := decoder.Decode(&fields); err != nil {
		return skill, warnings, fmt.Errorf("invalid YAML: %w", err)
	}
	if fields == nil {
		return skill, warnings, errors.New("frontmatter must be a mapping")
	}
	skill.Name, _ = fields["name"].(string)
	skill.Description, _ = fields["description"].(string)
	if !validName(skill.Name) {
		return skill, warnings, errors.New("name must be 1..64 lowercase letters/digits with single interior hyphens")
	}
	if skill.Name != filepath.Base(dir) {
		return skill, warnings, errors.New("name must match the skill directory")
	}
	skill.Description = strings.TrimSpace(skill.Description)
	if skill.Description == "" || utf8.RuneCountInString(skill.Description) > 1024 {
		return skill, warnings, errors.New("description must contain 1..1024 characters")
	}
	if disabled, ok := fields["disable-model-invocation"]; ok {
		value, valid := disabled.(bool)
		if !valid {
			return skill, warnings, errors.New("disable-model-invocation must be a YAML boolean")
		}
		skill.DisableModelInvocation = value
	}
	known := map[string]bool{"name": true, "description": true, "license": true, "compatibility": true, "metadata": true, "allowed-tools": true, "disable-model-invocation": true}
	if _, ok := fields["allowed-tools"]; ok {
		warnings = append(warnings, warning(skill.Path, "advisory-tools", "allowed-tools is documentation only; it does not grant or restrict runtime permissions"))
	}
	var keys []string
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !known[key] {
			warnings = append(warnings, warning(skill.Path, "unsupported-metadata", fmt.Sprintf("frontmatter field %q is not execution configuration; Python detection uses pyproject.toml and src layout", key)))
		}
	}
	return skill, warnings, nil
}

// readFile confines reads to the selected skill and rejects symlink components.
func readFile(dir, relative string) ([]byte, error) {
	if !filepath.IsLocal(relative) {
		return nil, errors.New("skills: non-local file path")
	}
	current := dir
	components := append([]string{"."}, strings.Split(relative, string(filepath.Separator))...)
	for _, component := range components {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("skills: symlink is not allowed: %s", current)
		}
		if current != filepath.Join(dir, relative) && !info.IsDir() {
			return nil, fmt.Errorf("skills: not a directory: %s", current)
		}
		if current == filepath.Join(dir, relative) && !info.Mode().IsRegular() {
			return nil, fmt.Errorf("skills: not a regular file: %s", current)
		}
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := r.Open(relative)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("skills: not a regular file: %s", relative)
	}
	return io.ReadAll(f)
}

func pythonModule(skill Skill) (*PythonModule, []Warning) {
	manifest, err := readFile(skill.Directory, "pyproject.toml")
	if os.IsNotExist(err) {
		return nil, nil
	}
	fail := func(message string) (*PythonModule, []Warning) {
		return nil, []Warning{warning(skill.Path, "python-disabled", message+"; using markdown only")}
	}
	if err != nil {
		return fail("cannot read pyproject.toml: " + err.Error())
	}
	importName := strings.ReplaceAll(skill.Name, "-", "_")
	if !importPattern.MatchString(importName) || pythonKeyword(importName) {
		return fail("skill name does not map to a valid Python identifier")
	}
	initRelative := filepath.Join("src", importName, "__init__.py")
	if _, err := readFile(skill.Directory, initRelative); err != nil {
		return fail("Python skill requires " + initRelative + ": " + err.Error())
	}
	if len(bytes.TrimSpace(manifest)) == 0 || !utf8.Valid(manifest) {
		return fail("pyproject.toml must contain UTF-8 package metadata")
	}
	module := &PythonModule{Name: skill.Name, ImportName: importName, Directory: skill.Directory, SourceDir: filepath.Join(skill.Directory, "src"), InitPath: filepath.Join(skill.Directory, initRelative), ManifestPath: filepath.Join(skill.Directory, "pyproject.toml"), Manifest: string(manifest)}
	return module, []Warning{warning(skill.Path, "trusted-executable", "Python skill executes as the owner; dependencies are not installed automatically")}
}

func pythonKeyword(name string) bool {
	switch name {
	case "False", "None", "True", "and", "as", "assert", "async", "await", "break", "class", "continue", "def", "del", "elif", "else", "except", "finally", "for", "from", "global", "if", "import", "in", "is", "lambda", "nonlocal", "not", "or", "pass", "raise", "return", "try", "while", "with", "yield":
		return true
	}
	return false
}

// ModelSkills derives model-visible entries from the owner catalog. A disabled
// winner stays disabled; it never exposes a lower-precedence enabled candidate.
func (c Catalog) ModelSkills() []Skill {
	items := []Skill{}
	for _, skill := range c.Skills {
		if !skill.DisableModelInvocation {
			items = append(items, skill)
		}
	}
	return items
}

// ModelCatalog also removes warnings identifying disabled skills. The owner
// catalog remains unchanged and carries every discovery warning for diagnosis.
func (c Catalog) ModelCatalog() Catalog {
	filtered := Catalog{Skills: c.ModelSkills(), Warnings: []Warning{}}
	disabled := map[string]bool{}
	for _, skill := range c.Skills {
		if skill.DisableModelInvocation {
			disabled[skill.Name] = true
		}
	}
	for _, warning := range c.Warnings {
		name := filepath.Base(warning.Path)
		if name == "SKILL.md" {
			name = filepath.Base(filepath.Dir(warning.Path))
		}
		if !disabled[name] {
			filtered.Warnings = append(filtered.Warnings, warning)
		}
	}
	return filtered
}

// PythonModules returns only model-enabled packages for automatic kernel load.
func (c Catalog) PythonModules() []PythonModule {
	return c.ModelCatalog().OwnerPythonModules()
}

// OwnerPythonModules includes disabled packages for explicit owner installation.
// Installing a package does not enable model discovery or automatic loading.
func (c Catalog) OwnerPythonModules() []PythonModule {
	modules := []PythonModule{}
	for _, skill := range c.Skills {
		if skill.Python != nil {
			modules = append(modules, *skill.Python)
		}
	}
	return modules
}

// Prompt emits descriptions, locations and import names only, never skill bodies.
func (c Catalog) Prompt() string {
	c = c.ModelCatalog()
	if len(c.Skills) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("\nAvailable skills (shared/configured are owner files; project skills come from .agents/skills in the cwd's Git work tree; read the full SKILL.md with skills.read before using a matching skill; a skill with python_import is preloaded in the REPL under that name (if it exports run, await name(...) runs it), and stead.load_skill(name) returns the module):\n")
	for _, skill := range c.Skills {
		metadata := struct {
			Name         string `json:"name"`
			Description  string `json:"description"`
			Path         string `json:"path"`
			Origin       string `json:"origin"`
			PythonImport string `json:"python_import,omitempty"`
		}{skill.Name, skill.Description, skill.Path, skill.Origin, skill.PythonImport}
		encoded, _ := json.Marshal(metadata)
		out.Write(encoded)
		out.WriteByte('\n')
	}
	return out.String()
}

// Read is an explicit owner operation and can read disabled skills.
func (m *Manager) Read(name string) (string, error) {
	return m.read(name, false)
}

// ReadModel refuses disabled skills even when the model already knows a name.
func (m *Manager) ReadModel(name string) (string, error) {
	return m.read(name, true)
}

func (m *Manager) read(name string, model bool) (string, error) {
	if !validName(name) {
		return "", errors.New("skills: invalid name")
	}
	catalog, err := m.Discover()
	if err != nil {
		return "", err
	}
	for _, skill := range catalog.Skills {
		if skill.Name == name {
			if model && skill.DisableModelInvocation {
				return "", ErrModelInvocationDisabled
			}
			data, err := readFile(skill.Directory, "SKILL.md")
			return string(data), err
		}
	}
	return "", fmt.Errorf("skills: %s: %w", name, os.ErrNotExist)
}

func (m *Manager) Create(name, markdown string) (Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.create(name, markdown, nil)
}

func (m *Manager) create(name, markdown string, files map[string]string) (Skill, error) {
	if !validName(name) {
		return Skill{}, errors.New("skills: invalid name")
	}
	dir := filepath.Join(m.managed, name)
	skill, _, err := parse(dir, markdown)
	if err != nil {
		return Skill{}, err
	}
	skill.Origin = OriginShared
	if err := privateDirectory(m.managed); err != nil {
		return Skill{}, err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return Skill{}, err
	}
	success := false
	defer func() {
		if !success {
			_ = os.RemoveAll(dir)
		}
	}()
	filesWithMarkdown := map[string]string{"SKILL.md": markdown}
	for path, content := range files {
		filesWithMarkdown[path] = content
	}
	for path, content := range filesWithMarkdown {
		absolute := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
			return Skill{}, err
		}
		if err := os.WriteFile(absolute, []byte(content), 0600); err != nil {
			return Skill{}, err
		}
	}
	module, _ := pythonModule(skill)
	if module != nil {
		skill.Type = "python"
		skill.PythonImport = module.ImportName
		skill.Python = module
	}
	success = true
	return skill, nil
}

// Update changes the shared skill, not a project/config override. It preserves
// accompanying package files. Updates become visible on the next discovery.
func (m *Manager) Update(name, markdown string) (Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validName(name) {
		return Skill{}, errors.New("skills: invalid name")
	}
	dir := filepath.Join(m.managed, name)
	skill, _, err := parse(dir, markdown)
	if err != nil {
		return Skill{}, err
	}
	skill.Origin = OriginShared
	if err := privateDirectory(m.managed); err != nil {
		return Skill{}, err
	}
	if _, err := readFile(dir, "SKILL.md"); err != nil {
		return Skill{}, err
	}
	f, err := os.CreateTemp(dir, ".SKILL-*")
	if err != nil {
		return Skill{}, err
	}
	defer os.Remove(f.Name())
	if _, err = f.WriteString(markdown); err != nil {
		f.Close()
		return Skill{}, err
	}
	if err = f.Close(); err != nil {
		return Skill{}, err
	}
	if err = os.Rename(f.Name(), skill.Path); err != nil {
		return Skill{}, err
	}
	module, _ := pythonModule(skill)
	if module != nil {
		skill.Type = "python"
		skill.PythonImport = module.ImportName
		skill.Python = module
	}
	return skill, nil
}

func (m *Manager) Delete(name string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validName(name) {
		return errors.New("skills: invalid name")
	}
	if err := privateDirectory(m.managed); err != nil {
		return err
	}
	dir := filepath.Join(m.managed, name)
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("skills: managed skill must be a directory, not a symlink")
	}
	return os.RemoveAll(dir)
}

func (m *Manager) Scaffold(name, description string, python bool) (Skill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !validName(name) {
		return Skill{}, errors.New("skills: invalid name")
	}
	importName := strings.ReplaceAll(name, "-", "_")
	if python && (!importPattern.MatchString(importName) || pythonKeyword(importName)) {
		return Skill{}, errors.New("skills: name must map to a valid Python identifier")
	}
	frontmatter, err := yaml.Marshal(map[string]string{"name": name, "description": description})
	if err != nil {
		return Skill{}, err
	}
	markdown := "---\n" + string(frontmatter) + "---\n\n# " + name + "\n\nAdd task-specific instructions here.\n"
	files := map[string]string{}
	if python {
		markdown += "\nPython API: read the module docstring, then call `await " + importName + ".run(text)`.\n"
		files["pyproject.toml"] = fmt.Sprintf("[project]\nname = %q\nversion = \"0.1.0\"\nrequires-python = \">=3.10\"\ndependencies = []\n\n[build-system]\nrequires = [\"hatchling\"]\nbuild-backend = \"hatchling.build\"\n\n[tool.hatch.build.targets.wheel]\npackages = [\"src/%s\"]\n", name, importName)
		files[filepath.Join("src", importName, "__init__.py")] = "\"\"\"Owner-maintained skill. Replace the example run implementation.\"\"\"\n\n\nasync def run(text: str) -> str:\n    \"\"\"Return text unchanged; replace with the skill's documented behavior.\"\"\"\n    return text\n"
	}
	return m.create(name, markdown, files)
}
