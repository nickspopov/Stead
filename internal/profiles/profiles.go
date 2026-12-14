// Package profiles creates, renames and archives the agent profiles of an Stead
// root (<root>/agents/<id>/). stead host calls it behind its API; the CLI calls
// it directly while no host runs. The registry is the directory scan: a
// profile is a directory under agents/ holding config.json.
package profiles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/service"
)

// DefaultID is the root's first agent; it cannot be archived.
const DefaultID = "default"

// IDPattern is an immutable profile id: the directory name under agents/.
var IDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

var (
	ErrInvalid  = errors.New("invalid profile request")
	ErrExists   = errors.New("profile already exists")
	ErrNotFound = errors.New("profile not found")
	ErrDefault  = errors.New("the default profile cannot be archived")
	ErrRunning  = errors.New("profile is running; stop it first")
)

// newTaskWorkers is the lower task pool of a created profile (spec §6.12).
const newTaskWorkers = 4

// Home is the directory of profile id.
func Home(root, id string) string { return filepath.Join(root, "agents", id) }

// Slug derives an id from a display name; "" when nothing usable remains.
func Slug(name string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r)):
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
		default:
			dash = true
		}
	}
	return strings.TrimRight(b.String()[:min(b.Len(), 32)], "-")
}

// CreateOptions describe a new profile. Name is required. ID defaults to
// Slug(Name). From (default DefaultID) supplies provider/model/thinking and
// the Slack owner and workspace IDs, never Slack tokens; Model
// ("provider/model") overrides its model. Copy lists root Markdown memory
// files copied from From: nil means human.md, empty means none. Role is the
// one line written into persona.md.
type CreateOptions struct {
	ID, Name, Role, Model, From string
	Copy                        []string
}

// Create writes <root>/agents/<id> with config.json and a memory repository
// seeded with persona.md (and the copied files), and returns the id.
func Create(ctx context.Context, root string, o CreateOptions) (string, error) {
	return create(ctx, root, o, nil)
}

// Import builds a stopped profile without copying any default memory. A preview
// exercises the same seed, database and file writes in a disposable directory.
func Import(ctx context.Context, root, id, name, model string, files map[string]string, apply bool, populate func(string) error) error {
	if !IDPattern.MatchString(id) || id == DefaultID {
		return fmt.Errorf("%w: a new non-default profile id is required", ErrInvalid)
	}
	_, err := create(ctx, root, CreateOptions{ID: id, Name: name, Model: model, Copy: []string{}}, &importSeed{files, apply, populate})
	return err
}

type importSeed struct {
	files    map[string]string
	apply    bool
	populate func(string) error
}

func create(ctx context.Context, root string, o CreateOptions, seed *importSeed) (string, error) {
	name, err := validName(o.Name)
	if err != nil {
		return "", err
	}
	id := o.ID
	if id == "" {
		id = Slug(name)
	}
	if !IDPattern.MatchString(id) {
		return "", fmt.Errorf("%w: id %q must match %s", ErrInvalid, id, IDPattern)
	}
	from := o.From
	if from == "" {
		from = DefaultID
	}
	if strings.ContainsAny(o.Role, "\r\n") || len(o.Role) > 200 {
		return "", fmt.Errorf("%w: role must be one line of at most 200 bytes", ErrInvalid)
	}
	copies := o.Copy
	if copies == nil {
		copies = []string{"human.md"}
	}
	for _, path := range copies {
		if strings.ContainsAny(path, `/\`) || !strings.HasSuffix(path, ".md") || strings.HasPrefix(path, ".") {
			return "", fmt.Errorf("%w: copy %q is not a root Markdown memory file", ErrInvalid, path)
		}
	}
	home := Home(root, id)
	if _, err := os.Lstat(home); err == nil {
		return "", fmt.Errorf("%w: %s", ErrExists, id)
	}
	sourceHome, err := existing(root, from)
	if err != nil {
		return "", fmt.Errorf("%w: from: %q is not a profile", ErrInvalid, from)
	}
	source, err := readConfig(sourceHome)
	if err != nil {
		return "", err
	}
	c := map[string]any{"name": name, "mode": "harness", "taskWorkers": newTaskWorkers}
	for _, key := range []string{"provider", "model", "thinking", "ownerUserId", "workspaceId"} {
		if v, ok := source[key]; ok {
			c[key] = v
		}
	}
	if o.Model != "" {
		provider, model, ok := strings.Cut(o.Model, "/")
		if !ok || provider == "" || model == "" {
			return "", fmt.Errorf("%w: model must be provider/model", ErrInvalid)
		}
		c["provider"], c["model"] = provider, model
		delete(c, "thinking")
	}
	if c["provider"] == nil || c["model"] == nil {
		return "", fmt.Errorf("%w: %s has no model; give provider/model", ErrInvalid, from)
	}
	files := map[string]string{"persona.md": persona(name, o.Role)}
	if len(copies) > 0 {
		mem, err := memory.Open(filepath.Join(sourceHome, "memory"))
		if err != nil {
			return "", err
		}
		for _, path := range copies {
			content, err := mem.Read(ctx, path)
			if errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("%w: %s has no memory file %s", ErrInvalid, from, path)
			}
			if err != nil {
				return "", err
			}
			files[path] = content
		}
	}
	// Build aside and rename into place: a host scan never sees half a profile.
	parent := filepath.Join(root, "agents")
	if seed != nil && !seed.apply {
		parent = ""
	}
	staging, err := os.MkdirTemp(parent, ".create-"+id+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(staging)
	if err = writeConfig(staging, c); err != nil {
		return "", err
	}
	mem, err := memory.Open(filepath.Join(staging, "memory"))
	if err != nil {
		return "", err
	}
	if err = mem.Init(ctx); err != nil {
		return "", err
	}
	snapshot, err := mem.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	var remove []string
	if seed != nil {
		files = seed.files
		paths, err := mem.PathsAt(ctx, snapshot.Revision)
		if err != nil {
			return "", err
		}
		for _, path := range paths {
			if _, ok := files[path]; !ok {
				remove = append(remove, path)
			}
		}
	}
	if _, err = mem.CommitAt(ctx, snapshot.Revision, files, remove, "Seed profile "+id); err != nil {
		return "", err
	}
	if seed != nil {
		if err = seed.populate(staging); err != nil {
			return "", err
		}
		owner, err := service.Acquire(staging)
		if err != nil {
			return "", err
		}
		if err = errors.Join(owner.WriteStatus(service.Status{State: "stopped", Intent: "stopped"}), owner.Close()); err != nil {
			return "", err
		}
		if !seed.apply {
			return id, nil
		}
		if err = ctx.Err(); err != nil {
			return "", err
		}
	}
	if err = os.Rename(staging, home); err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("%w: %s", ErrExists, id)
		}
		return "", err
	}
	return id, nil
}

func persona(name, role string) string {
	text := "# Persona\n\nI am " + name + ", the owner's agent."
	if role = strings.TrimSpace(role); role != "" {
		text += " Role: " + strings.TrimSuffix(role, ".") + "."
	}
	return text + "\n"
}

// Rename sets the display name in config.json; the id stays.
func Rename(root, id, name string) error {
	name, err := validName(name)
	if err != nil {
		return err
	}
	home, err := existing(root, id)
	if err != nil {
		return err
	}
	c, err := readConfig(home)
	if err != nil {
		return err
	}
	c["name"] = name
	return writeConfig(home, c)
}

// Archive moves a stopped profile to <root>/archive/<id>-<UTC time> and
// returns that directory name. It holds the profile lock while moving, so a
// running profile (host or single-home daemon) answers ErrRunning. The
// default profile and host.json's defaultAgent (the host refuses to start
// without it) answer ErrDefault.
func Archive(root, id string, now time.Time) (string, error) {
	if id == DefaultID {
		return "", ErrDefault
	}
	data, err := os.ReadFile(filepath.Join(root, "host.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err == nil {
		var host struct {
			DefaultAgent string `json:"defaultAgent"`
		}
		if err = json.Unmarshal(data, &host); err != nil {
			return "", fmt.Errorf("host.json: %w", err)
		}
		if host.DefaultAgent == id {
			return "", fmt.Errorf("%w: %s is defaultAgent in host.json; select another there first", ErrDefault, id)
		}
	}
	home, err := existing(root, id)
	if err != nil {
		return "", err
	}
	owner, err := service.Acquire(home)
	if errors.Is(err, service.ErrOwned) {
		return "", fmt.Errorf("%w: %s", ErrRunning, id)
	}
	if err != nil {
		return "", err
	}
	defer owner.Close()
	if err = os.MkdirAll(filepath.Join(root, "archive"), 0700); err != nil {
		return "", err
	}
	name := id + "-" + now.UTC().Format("20060102T150405Z")
	if err = os.Rename(home, filepath.Join(root, "archive", name)); err != nil {
		return "", err
	}
	return name, nil
}

func validName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", fmt.Errorf("%w: name must be 1-64 bytes without control characters", ErrInvalid)
	}
	return name, nil
}

func existing(root, id string) (string, error) {
	if !IDPattern.MatchString(id) {
		return "", fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	// Lstat both levels: a symlinked profile directory or config could lead outside the root.
	home := Home(root, id)
	if info, err := os.Lstat(home); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if info, err := os.Lstat(filepath.Join(home, "config.json")); err != nil || !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	return home, nil
}

func readConfig(home string) (map[string]any, error) {
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		return nil, err
	}
	var c map[string]any
	if err = json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(home, "config.json"), err)
	}
	return c, nil
}

// writeConfig replaces config.json atomically.
func writeConfig(home string, c map[string]any) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(home, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(append(data, '\n')); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(home, "config.json"))
}
