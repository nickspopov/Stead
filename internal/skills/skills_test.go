package skills

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newManager(t *testing.T, project, config []string) *Manager {
	t.Helper()
	m, err := New(Config{AgentHome: t.TempDir(), ProjectPaths: project, ConfigPaths: config})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func fixture(t *testing.T, root, name, description, body string) string {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	content := "---\nname: " + name + "\ndescription: " + description + "\n---\n" + body
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func hasWarning(c Catalog, code string) bool {
	for _, w := range c.Warnings {
		if w.Code == code {
			return true
		}
	}
	return false
}

func TestPrecedenceProgressiveReadAndReload(t *testing.T) {
	project := t.TempDir()
	config := t.TempDir()
	m := newManager(t, []string{project}, []string{config})
	fixture(t, m.managed, "task-guide", "Shared guide", "SHARED SECRET BODY")
	fixture(t, project, "task-guide", "Project guide", "PROJECT SECRET BODY")
	configDir := fixture(t, config, "task-guide", "Configured guide", "CONFIG SECRET BODY")
	fixture(t, project, "a-guide", "Other guide", "ANOTHER BODY")
	catalog, err := m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Skills) != 2 || catalog.Skills[0].Name != "a-guide" || catalog.Skills[1].Directory != configDir {
		t.Fatalf("catalog: %+v", catalog)
	}
	if !hasWarning(catalog, "collision") {
		t.Fatal("missing collision warning")
	}
	prompt := catalog.Prompt()
	if !strings.Contains(prompt, "Configured guide") || strings.Contains(prompt, "SECRET BODY") || strings.Contains(prompt, "ANOTHER BODY") {
		t.Fatalf("not progressive: %s", prompt)
	}
	body, err := m.Read("task-guide")
	if err != nil || !strings.Contains(body, "CONFIG SECRET BODY") {
		t.Fatalf("read: %q %v", body, err)
	}
	if err := os.RemoveAll(configDir); err != nil {
		t.Fatal(err)
	}
	body, err = m.Read("task-guide")
	if err != nil || !strings.Contains(body, "PROJECT SECRET BODY") {
		t.Fatalf("stale read: %q %v", body, err)
	}
}

func TestMalformedFrontmatterAndInvalidOverride(t *testing.T) {
	higher := t.TempDir()
	m := newManager(t, nil, []string{higher})
	fixture(t, m.managed, "good-skill", "A usable skill", "BODY")
	cases := map[string]string{
		"good-skill":        "---\nname: good-skill\n---\nMissing description",
		"no-frontmatter":    "# Instructions only",
		"bad-yaml":          "---\nname: [\ndescription: A skill\n---\n",
		"no-description":    "---\nname: no-description\n---\n",
		"wrong-name":        "---\nname: different-name\ndescription: A skill\n---\n",
		"duplicate":         "---\nname: duplicate\nname: duplicate\ndescription: A skill\n---\n",
		"typed-description": "---\nname: typed-description\ndescription: 42\n---\n",
	}
	for name, content := range cases {
		dir := filepath.Join(higher, name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	catalog, err := m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Skills) != 1 || catalog.Skills[0].Directory != filepath.Join(m.managed, "good-skill") {
		t.Fatalf("invalid override won: %+v", catalog)
	}
	invalid := 0
	for _, w := range catalog.Warnings {
		if w.Code == "invalid-frontmatter" {
			invalid++
		}
	}
	if invalid != len(cases) {
		t.Fatalf("warnings: %+v", catalog.Warnings)
	}
}

func TestPythonManifestAndExecutionMetadataWarnings(t *testing.T) {
	m := newManager(t, nil, nil)
	skill, err := m.Scaffold("count-words", "Count words in a text", true)
	if err != nil {
		t.Fatal(err)
	}
	if skill.Type != "python" || skill.PythonImport != "count_words" {
		t.Fatalf("skill: %+v", skill)
	}
	if err := os.WriteFile(filepath.Join(m.managed, "count-words", "IMPORTED"), []byte("not executed"), 0600); err != nil {
		t.Fatal(err)
	}
	other := fixture(t, m.managed, "incomplete", "A markdown fallback", "BODY")
	if err := os.WriteFile(filepath.Join(other, "pyproject.toml"), []byte("[project]\nname = 'incomplete'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	metadata := fixture(t, m.managed, "metadata-skill", "Declarative fields only", "BODY")
	if err := os.WriteFile(filepath.Join(metadata, "SKILL.md"), []byte("---\nname: metadata-skill\ndescription: Declarative fields only\npython_import: arbitrary_module\n---\nBODY"), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err := m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	modules := catalog.PythonModules()
	if len(modules) != 1 || modules[0].ImportName != "count_words" || !strings.Contains(modules[0].Manifest, "dependencies = []") {
		t.Fatalf("modules: %+v", modules)
	}
	if modules[0].SourceDir != filepath.Join(skill.Directory, "src") || modules[0].InitPath != filepath.Join(skill.Directory, "src/count_words/__init__.py") {
		t.Fatalf("paths: %+v", modules[0])
	}
	if !hasWarning(catalog, "python-disabled") || !hasWarning(catalog, "unsupported-metadata") || !hasWarning(catalog, "trusted-executable") {
		t.Fatalf("warnings: %+v", catalog.Warnings)
	}
	if strings.Contains(catalog.Prompt(), "dependencies = []") {
		t.Fatal("manifest leaked into prompt")
	}
	if _, err = m.Scaffold("async", "A Python keyword", true); err == nil {
		t.Fatal("accepted keyword")
	}
}

func TestCRUDPrivateFilesAndTraversal(t *testing.T) {
	m := newManager(t, nil, nil)
	skill, err := m.Scaffold("simple-guide", "Use for a simple task", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Scaffold("simple-guide", "Duplicate", false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("duplicate: %v", err)
	}
	updated := "---\nname: simple-guide\ndescription: Updated task\n---\nNEW BODY\n"
	if _, err = m.Update("simple-guide", updated); err != nil {
		t.Fatal(err)
	}
	got, err := m.Read("simple-guide")
	if err != nil || got != updated {
		t.Fatalf("update: %q %v", got, err)
	}
	for _, path := range []string{m.managed, skill.Directory, skill.Path} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0077 != 0 {
			t.Errorf("not private: %s %v", path, info.Mode())
		}
	}
	for _, name := range []string{"../escape", "/absolute", "UPPER", "has--gap", "with_under", "-leading", "trailing-", strings.Repeat("a", 65)} {
		if _, err = m.Create(name, updated); err == nil {
			t.Errorf("Create accepted %q", name)
		}
		if _, err = m.Read(name); err == nil {
			t.Errorf("Read accepted %q", name)
		}
		if err = m.Delete(name); err == nil {
			t.Errorf("Delete accepted %q", name)
		}
	}
	if err = m.Delete("simple-guide"); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Read("simple-guide"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted read: %v", err)
	}
	if _, err = m.Update("simple-guide", updated); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing update: %v", err)
	}
	if _, err = m.Create("simple-guide", updated); err != nil {
		t.Fatal(err)
	}
}

func TestSymlinksRejectedAndExplicitRootsOnly(t *testing.T) {
	m := newManager(t, nil, nil)
	outside := t.TempDir()
	victim := fixture(t, outside, "outside-skill", "Must not load implicitly", "PRIVATE BODY")
	catalog, err := m.Discover()
	if err != nil || len(catalog.Skills) != 0 {
		t.Fatalf("implicit discovery: %+v %v", catalog, err)
	}
	if err = os.Symlink(victim, filepath.Join(m.managed, "outside-skill")); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(m.managed, "linked-skill")
	if err = os.Mkdir(linked, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(filepath.Join(victim, "SKILL.md"), filepath.Join(linked, "SKILL.md")); err != nil {
		t.Fatal(err)
	}
	catalog, err = m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Skills) != 0 || !hasWarning(catalog, "symlink") || !hasWarning(catalog, "unreadable-skill") {
		t.Fatalf("links: %+v", catalog)
	}
	if err = m.Delete("outside-skill"); err == nil {
		t.Fatal("delete followed symlink")
	}
	if _, err = os.Stat(filepath.Join(victim, "SKILL.md")); err != nil {
		t.Fatal("outside file changed", err)
	}
	home := t.TempDir()
	if err = os.Symlink(outside, filepath.Join(home, "skills")); err != nil {
		t.Fatal(err)
	}
	if _, err = New(Config{AgentHome: home}); err == nil {
		t.Fatal("accepted managed root symlink")
	}
}

func TestExistingManagedDirectoryMustBePrivate(t *testing.T) {
	home := t.TempDir()
	managed := filepath.Join(home, "skills")
	if err := os.Mkdir(managed, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(managed, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{AgentHome: home}); err == nil {
		t.Fatal("accepted public managed directory")
	}
}

func TestDisableModelInvocationKeepsOwnerAccessButFiltersModel(t *testing.T) {
	config := t.TempDir()
	m := newManager(t, nil, []string{config})
	fixture(t, m.managed, "owner-only", "Lower enabled candidate", "LOWER BODY")
	// Use a second manager to scaffold a valid higher-precedence Python package.
	higher, err := New(Config{AgentHome: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	disabled, err := higher.Scaffold("owner-only", "Owner-only tool", true)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(disabled.Directory, filepath.Join(config, "owner-only")); err != nil {
		t.Fatal(err)
	}
	content := "---\n'name': 'owner-only'\n\"description\": \"Owner-only tool: explicit use\"\n'disable-model-invocation': true\n---\nPRIVATE INSTRUCTIONS\n"
	if err = os.WriteFile(filepath.Join(config, "owner-only", "SKILL.md"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	fixture(t, m.managed, "model-guide", "Normal model task", "MODEL BODY")
	catalog, err := m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Skills) != 2 || len(catalog.ModelSkills()) != 1 || catalog.ModelSkills()[0].Name != "model-guide" {
		t.Fatalf("owner/model views: %+v %+v", catalog.Skills, catalog.ModelSkills())
	}
	if len(catalog.PythonModules()) != 0 || len(catalog.OwnerPythonModules()) != 1 {
		t.Fatalf("autoload includes owner-only package: %+v", catalog)
	}
	prompt := catalog.Prompt()
	if strings.Contains(prompt, "owner-only") || strings.Contains(prompt, "PRIVATE INSTRUCTIONS") || !strings.Contains(prompt, "model-guide") {
		t.Fatalf("prompt: %s", prompt)
	}
	modelCatalog := catalog.ModelCatalog()
	if len(modelCatalog.Warnings) != 0 {
		t.Fatalf("disabled metadata warnings leaked: %+v", modelCatalog.Warnings)
	}
	if !hasWarning(catalog, "collision") || !hasWarning(catalog, "trusted-executable") {
		t.Fatalf("owner diagnostics lost: %+v", catalog.Warnings)
	}
	if _, err = m.ReadModel("owner-only"); !errors.Is(err, ErrModelInvocationDisabled) {
		t.Fatalf("model direct read allowed: %v", err)
	}
	ownerBody, err := m.Read("owner-only")
	if err != nil || ownerBody != content {
		t.Fatalf("owner read: %q %v", ownerBody, err)
	}
	if _, err = m.ReadModel("model-guide"); err != nil {
		t.Fatal(err)
	}
	// A disk metadata edit becomes visible next discovery without another source
	// of enablement state or a cached override.
	enabled := strings.Replace(content, "'disable-model-invocation': true", "'disable-model-invocation': false", 1)
	if err = os.WriteFile(filepath.Join(config, "owner-only", "SKILL.md"), []byte(enabled), 0600); err != nil {
		t.Fatal(err)
	}
	catalog, err = m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.ModelSkills()) != 2 || len(catalog.PythonModules()) != 1 {
		t.Fatalf("metadata edit stale: %+v", catalog)
	}
	if _, err = m.ReadModel("owner-only"); err != nil {
		t.Fatal(err)
	}
}

func TestDisableModelInvocationRequiresBooleanAndQuotedYAMLIsCanonical(t *testing.T) {
	m := newManager(t, nil, nil)
	quoted := "---\n\"name\": \"quoted-skill\"\n'description': 'Read quoted YAML: correct values'\n\"disable-model-invocation\": false\n---\nBODY\n"
	if _, err := m.Create("quoted-skill", quoted); err != nil {
		t.Fatal(err)
	}
	catalog, err := m.Discover()
	if err != nil || len(catalog.ModelSkills()) != 1 {
		t.Fatalf("quoted YAML: %+v %v", catalog, err)
	}
	for _, value := range []string{`"true"`, `'false'`, "1", "null", "[true]", "{enabled: true}"} {
		invalid := "---\nname: invalid-flag\ndescription: Invalid flag\ndisable-model-invocation: " + value + "\n---\nBODY\n"
		dir := filepath.Join(m.managed, "invalid-flag")
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		catalog, err = m.Discover()
		if err != nil {
			t.Fatal(err)
		}
		if len(catalog.Skills) != 1 || !hasWarning(catalog, "invalid-frontmatter") {
			t.Fatalf("accepted non-boolean %s: %+v", value, catalog)
		}
	}
}

func TestProjectLocalDiscovery(t *testing.T) {
	repo := t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(repo, "internal", "pkg")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if got := ProjectRoot(nested); got != repo {
		t.Fatalf("project root: %q", got)
	}
	if got := ProjectRoot(t.TempDir()); got != "" {
		t.Fatalf("outside git: %q", got)
	}
	collection := filepath.Join(repo, ".agents", "skills")
	fixture(t, collection, "repo-guide", "Repository guide", "REPO BODY")
	fixture(t, collection, "shared-guide", "Project copy", "PROJECT BODY")
	python := fixture(t, collection, "repo-tool", "Repository tool", "TOOL BODY")
	if err := os.WriteFile(filepath.Join(python, "pyproject.toml"), []byte("[project]\nname = 'repo-tool'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(python, "src", "repo_tool"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(python, "src", "repo_tool", "__init__.py"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	fixture(t, collection, "broken", "", "BODY")

	base := newManager(t, nil, nil)
	fixture(t, base.managed, "shared-guide", "Owner copy", "OWNER BODY")
	if base.ForProject("") != base {
		t.Fatal("empty project root must not change the manager")
	}
	m := base.ForProject(ProjectRoot(nested))
	catalog, err := m.Discover()
	if err != nil {
		t.Fatal(err)
	}
	origins := map[string]string{}
	for _, skill := range catalog.Skills {
		origins[skill.Name] = skill.Origin
		if skill.Name == "repo-tool" && (skill.Type != "markdown" || skill.Python != nil) {
			t.Fatalf("project Python skill was enabled: %+v", skill)
		}
	}
	want := map[string]string{"repo-guide": OriginProject, "repo-tool": OriginProject, "shared-guide": OriginShared}
	if len(origins) != len(want) {
		t.Fatalf("skills: %+v", catalog.Skills)
	}
	for name, origin := range want {
		if origins[name] != origin {
			t.Fatalf("%s origin %q, want %q", name, origins[name], origin)
		}
	}
	for _, code := range []string{"project-python-disabled", "collision", "invalid-frontmatter"} {
		if !hasWarning(catalog, code) {
			t.Fatalf("missing %s warning: %+v", code, catalog.Warnings)
		}
	}
	if len(catalog.PythonModules()) != 0 {
		t.Fatalf("project modules loaded: %+v", catalog.PythonModules())
	}
	if !strings.Contains(catalog.Prompt(), `"origin":"project"`) {
		t.Fatalf("prompt lacks origin: %s", catalog.Prompt())
	}
	if body, err := m.ReadModel("repo-guide"); err != nil || !strings.Contains(body, "REPO BODY") {
		t.Fatalf("read: %q %v", body, err)
	}
	if _, err := base.Read("repo-guide"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("base manager sees project skill: %v", err)
	}
	if skill, err := m.Create("new-skill", "---\nname: new-skill\ndescription: Created\n---\n"); err != nil || skill.Origin != OriginShared || filepath.Dir(skill.Directory) != base.managed {
		t.Fatalf("create through project view: %+v %v", skill, err)
	}
}

func TestRepositorySkillsAreValid(t *testing.T) {
	root := ProjectRoot(".")
	if root == "" {
		t.Skip("not in a Git work tree")
	}
	catalog, err := newManager(t, nil, nil).ForProject(root).Discover()
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Warnings) != 0 {
		t.Fatalf("warnings: %+v", catalog.Warnings)
	}
}
