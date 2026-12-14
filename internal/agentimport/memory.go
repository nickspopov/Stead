package agentimport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/memory"
)

// Memory is a source agent's memory mapped onto Stead's layout. Files holds
// Markdown relative to the new memory root: root files are always visible,
// nested files are deferred. Skills holds inert skill files relative to the
// imported skills root, keyed name/relative/path.
type Memory struct {
	Files    map[string]string
	Skills   map[string][]byte
	Warnings []string
}

const maxSkillFileBytes = 1 << 20

var (
	wikiLink        = regexp.MustCompile(`\[\[([^\[\]\n]+)\]\]`)
	errNotRegular   = errors.New("not a regular file")
	errFileTooLarge = errors.New("file too large")
	errNotText      = errors.New("not UTF-8 text within the memory file limit")
)

type note struct {
	source, target string
	content        string
}

// ReadMemory reads memfs/<agentID>/memory under root. Without a root
// MEMORY.md the source uses its older layout: system/ (nested too) is always
// visible and is flattened into root files joined with "_", and root notes
// outside system/ move to notes/ so they stay deferred. With a root MEMORY.md
// root files stay always visible and nested ones deferred. Wiki links
// ([[path]]) are rewritten to moved notes; others are counted in Warnings.
func ReadMemory(ctx context.Context, root *os.Root, agentID string) (Memory, error) {
	if agentID == "" || strings.HasPrefix(agentID, ".") || strings.ContainsAny(agentID, `/\`) {
		return Memory{}, errors.New("invalid agent ID")
	}
	dir := path.Join("memfs", agentID, "memory")
	for _, p := range []string{"memfs", path.Dir(dir), dir} {
		info, err := root.Lstat(p)
		if err != nil {
			return Memory{}, fmt.Errorf("agent memory: %w", err)
		}
		if !info.IsDir() {
			return Memory{}, fmt.Errorf("agent memory: %s is not a directory", p)
		}
	}
	_, err := root.Lstat(path.Join(dir, "MEMORY.md"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Memory{}, err
	}
	rootIndex := err == nil

	m := Memory{Files: map[string]string{}, Skills: map[string][]byte{}}
	var notes []note
	targets := map[string]string{} // lower-case target -> source, for collisions on case-insensitive disks
	err = fs.WalkDir(root.FS(), dir, func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == dir {
			return nil
		}
		rel := strings.TrimPrefix(name, dir+"/")
		switch {
		case strings.HasPrefix(d.Name(), "."):
			if rel != ".git" {
				m.warn("memory", rel, "hidden entry not imported")
			}
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.Type()&fs.ModeSymlink != 0:
			m.warn("memory", rel, "symlink not imported")
			return nil
		case d.IsDir() && rel == "skills":
			if err := m.readSkills(ctx, root, name); err != nil {
				return err
			}
			return fs.SkipDir
		case d.IsDir():
			return nil
		case !d.Type().IsRegular():
			m.warn("memory", rel, "special file not imported")
			return nil
		case !strings.HasSuffix(rel, ".md"):
			m.warn("memory", rel, "non-Markdown file not imported")
			return nil
		case strings.ContainsAny(rel, "\\") || strings.ContainsFunc(rel, func(r rune) bool { return r < 32 || r == 127 }):
			m.warn("memory", rel, "path not valid in Stead memory")
			return nil
		}
		target, core := mapPath(rel, rootIndex)
		if previous, ok := targets[strings.ToLower(target)]; ok {
			if core {
				return fmt.Errorf("always-visible memory %q maps to %q like %q", rel, target, previous)
			}
			m.warn("memory", rel, fmt.Sprintf("not imported: maps to %q like %q", target, previous))
			return nil
		}
		data, err := readRegular(root, name, memory.MaxBlobBytes)
		if err == nil && (!utf8.Valid(data) || strings.ContainsRune(string(data), 0) || utf8.RuneCount(data) > memory.MaxFileChars) {
			err = errNotText
		}
		if errors.Is(err, errFileTooLarge) || errors.Is(err, errNotRegular) || errors.Is(err, errNotText) {
			if core {
				return fmt.Errorf("always-visible memory %q: %w", rel, err)
			}
			m.warn("memory", rel, "not imported: "+err.Error())
			return nil
		}
		if err != nil {
			return err
		}
		targets[strings.ToLower(target)] = rel
		notes = append(notes, note{rel, target, string(data)})
		return nil
	})
	if err != nil {
		return Memory{}, err
	}

	moved := map[string]string{}
	for _, n := range notes {
		moved[n.source] = n.target
	}
	for _, n := range notes {
		content, unmapped, skillLinks := rewriteLinks(n.content, moved, rootIndex)
		if unmapped > 0 {
			m.warn("memory", n.source, fmt.Sprintf("%d links do not resolve to imported memory", unmapped))
		}
		if skillLinks > 0 {
			m.warn("memory", n.source, fmt.Sprintf("%d links point to skills, which are no longer in memory", skillLinks))
		}
		if utf8.RuneCountInString(content) > memory.MaxFileChars {
			return Memory{}, fmt.Errorf("memory %q exceeds %d characters after link rewrite", n.source, memory.MaxFileChars)
		}
		m.Files[n.target] = content
	}
	return m, nil
}

func mapPath(rel string, rootIndex bool) (target string, core bool) {
	switch {
	case rootIndex:
		return rel, !strings.Contains(rel, "/")
	case strings.HasPrefix(rel, "system/"):
		return strings.ReplaceAll(strings.TrimPrefix(rel, "system/"), "/", "_"), true
	case !strings.Contains(rel, "/"):
		return "notes/" + rel, false
	}
	return rel, false
}

// rewriteLinks maps [[target#anchor|alias]] links whose target names an
// imported note, with or without .md. Links to directories whose paths did not
// change are kept; links to skills and anything else are counted.
func rewriteLinks(content string, moved map[string]string, rootIndex bool) (string, int, int) {
	unmapped, skillLinks := 0, 0
	content = wikiLink.ReplaceAllStringFunc(content, func(link string) string {
		inner := link[2 : len(link)-2]
		target, rest := inner, ""
		if i := strings.IndexAny(inner, "#|"); i >= 0 {
			target, rest = inner[:i], inner[i:]
		}
		if mapped, ok := moved[target]; ok {
			return "[[" + mapped + rest + "]]"
		}
		if mapped, ok := moved[target+".md"]; ok {
			return "[[" + strings.TrimSuffix(mapped, ".md") + rest + "]]"
		}
		if target == "skills" || strings.HasPrefix(target, "skills/") {
			skillLinks++
			return link
		}
		directory := strings.TrimSuffix(target, "/")
		if rootIndex || (directory != "system" && !strings.HasPrefix(directory, "system/")) {
			for source := range moved {
				if strings.HasPrefix(source, directory+"/") {
					return link
				}
			}
		}
		unmapped++
		return link
	})
	return content, unmapped, skillLinks
}

// readSkills keeps every regular file of skills/<name>/ that has a SKILL.md,
// including scripts, references and assets, as inert bytes.
func (m *Memory) readSkills(ctx context.Context, root *os.Root, dir string) error {
	entries, err := fs.ReadDir(root.FS(), dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		skill := path.Join(dir, name)
		switch {
		case strings.HasPrefix(name, "."):
			m.warn("skills", name, "hidden entry not imported")
			continue
		case !entry.IsDir():
			m.warn("skills", name, "not a skill directory")
			continue
		}
		if info, err := root.Lstat(path.Join(skill, "SKILL.md")); err != nil || !info.Mode().IsRegular() {
			m.warn("skills", name, "no regular SKILL.md; skill not imported")
			continue
		}
		err := fs.WalkDir(root.FS(), skill, func(file string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel := name + strings.TrimPrefix(file, skill)
			switch {
			case file == skill:
				return nil
			case strings.HasPrefix(d.Name(), "."):
				m.warn("skills", rel, "hidden entry not imported")
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			case d.Type()&fs.ModeSymlink != 0:
				m.warn("skills", rel, "symlink not imported")
				return nil
			case d.IsDir():
				return nil
			case !d.Type().IsRegular():
				m.warn("skills", rel, "special file not imported")
				return nil
			}
			data, err := readRegular(root, file, maxSkillFileBytes)
			if errors.Is(err, errFileTooLarge) || errors.Is(err, errNotRegular) {
				m.warn("skills", rel, "not imported: "+err.Error())
				return nil
			}
			if err != nil {
				return err
			}
			m.Skills[rel] = data
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func readRegular(root *os.Root, name string, limit int64) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular
	}
	if info.Size() > limit {
		return nil, errFileTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, errFileTooLarge
	}
	return data, err
}

func (m *Memory) warn(area, name, message string) {
	m.Warnings = append(m.Warnings, fmt.Sprintf("%s: %q: %s", area, name, message))
}
