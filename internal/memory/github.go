package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const (
	githubHost             = "github.com"
	githubLookupTimeout    = 30 * time.Second
	githubPushTimeout      = 2 * time.Minute
	githubLocalGitTimeout  = 30 * time.Second
	maxGitHubMetadataBytes = 1 << 20
	maxGitPorcelainBytes   = 64 << 10
)

// Fixed, status-safe errors containing no untrusted data or subprocess output.
var (
	ErrGitHubInvalidRepo      = errors.New("GitHub repository must be OWNER/NAME")
	ErrGitHubInvalidRepoID    = errors.New("GitHub repository ID must be positive")
	ErrGitHubInvalidRevision  = errors.New("GitHub push requires an immutable commit SHA")
	ErrGitHubInvalidMemory    = errors.New("memory repository is not valid")
	ErrGitHubCLINotFound      = errors.New("gh CLI is not installed")
	ErrGitHubLookupFailed     = errors.New("GitHub repository verification failed")
	ErrGitHubInvalidMetadata  = errors.New("GitHub repository metadata is incomplete or invalid")
	ErrGitHubRepoMismatch     = errors.New("GitHub repository name does not match")
	ErrGitHubRepoIDMismatch   = errors.New("GitHub repository ID does not match configured repository")
	ErrGitHubRepoNotPrivate   = errors.New("GitHub repository is not private")
	ErrGitHubRepoArchived     = errors.New("GitHub repository is archived")
	ErrGitHubRepoDisabled     = errors.New("GitHub repository is disabled")
	ErrGitHubNoPushPermission = errors.New("GitHub account lacks push permission for repository")
	ErrGitHubPushRejected     = errors.New("GitHub push rejected; remote main is ahead or has diverged")
	ErrGitHubPushFailed       = errors.New("GitHub push failed")
	ErrGitHubTimedOut         = errors.New("GitHub operation timed out")
)

type githubRepoLookup func(ctx context.Context, repo string) ([]byte, error)
type githubPushFunc func(ctx context.Context, bareDir, repo, revision string) error

type githubRepoMetadata struct {
	ID          *int64 `json:"id"`
	FullName    string `json:"full_name"`
	Private     *bool  `json:"private"`
	Visibility  string `json:"visibility"`
	Archived    *bool  `json:"archived"`
	Disabled    *bool  `json:"disabled"`
	Permissions *struct {
		Push *bool `json:"push"`
	} `json:"permissions"`
}

// ValidGitHubRepo reports whether repo is a strict OWNER/NAME identifier with
// no URL, credentials, path traversal, or .git suffix.
func ValidGitHubRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || strings.Contains(name, "/") {
		return false
	}
	if len(owner) < 1 || len(owner) > 39 || owner[0] == '-' || owner[len(owner)-1] == '-' {
		return false
	}
	for i := 0; i < len(owner); i++ {
		if !isASCIIAlnum(owner[i]) && owner[i] != '-' {
			return false
		}
	}
	if len(name) < 1 || len(name) > 100 || name == "." || name == ".." {
		return false
	}
	if strings.HasSuffix(strings.ToLower(name), ".git") {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !isASCIIAlnum(c) && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// PrivateGitHubID verifies that repo exists on github.com as a private,
// active, pushable repository matching repo exactly and returns its numeric ID.
func PrivateGitHubID(ctx context.Context, repo string) (int64, error) {
	return privateGitHubID(ctx, repo, defaultGitHubLookup)
}

func privateGitHubID(ctx context.Context, repo string, lookup githubRepoLookup) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if !ValidGitHubRepo(repo) {
		return 0, ErrGitHubInvalidRepo
	}
	raw, err := lookup(ctx, repo)
	if err != nil {
		return 0, err
	}
	return parseGitHubRepoMetadata(repo, raw)
}

func parseGitHubRepoMetadata(repo string, raw []byte) (int64, error) {
	var meta githubRepoMetadata
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&meta); err != nil {
		return 0, ErrGitHubInvalidMetadata
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return 0, ErrGitHubInvalidMetadata
	}
	if meta.ID == nil || *meta.ID <= 0 {
		return 0, ErrGitHubInvalidMetadata
	}
	if meta.FullName != repo {
		return 0, ErrGitHubRepoMismatch
	}
	if meta.Private == nil || meta.Visibility == "" {
		return 0, ErrGitHubInvalidMetadata
	}
	if !*meta.Private || meta.Visibility != "private" {
		return 0, ErrGitHubRepoNotPrivate
	}
	if meta.Archived == nil || meta.Disabled == nil {
		return 0, ErrGitHubInvalidMetadata
	}
	if *meta.Archived {
		return 0, ErrGitHubRepoArchived
	}
	if *meta.Disabled {
		return 0, ErrGitHubRepoDisabled
	}
	if meta.Permissions == nil || meta.Permissions.Push == nil {
		return 0, ErrGitHubInvalidMetadata
	}
	if !*meta.Permissions.Push {
		return 0, ErrGitHubNoPushPermission
	}
	return *meta.ID, nil
}

// PushPrivateGitHub verifies that repo is still the configured private
// github.com repository and fast-forward pushes only revision to refs/heads/main
// from a disposable bare Git directory.
func (m *Memory) PushPrivateGitHub(ctx context.Context, repo string, repoID int64, revision string) error {
	return m.pushPrivateGitHub(ctx, repo, repoID, revision, defaultGitHubLookup, m.pushGitHub)
}

func (m *Memory) pushPrivateGitHub(
	ctx context.Context,
	repo string,
	repoID int64,
	revision string,
	lookup githubRepoLookup,
	push githubPushFunc,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m == nil || m.root == "" || m.git == "" {
		return ErrGitHubInvalidMemory
	}
	if !ValidGitHubRepo(repo) {
		return ErrGitHubInvalidRepo
	}
	if repoID <= 0 {
		return ErrGitHubInvalidRepoID
	}
	if err := revisionSyntax(revision); err != nil {
		return ErrGitHubInvalidRevision
	}
	if err := confinedDirectory(m.root, false); err != nil {
		return ErrGitHubInvalidMemory
	}
	if err := m.validateRepository(); err != nil {
		return ErrGitHubInvalidMemory
	}
	objectsDir := filepath.Join(m.root, ".git", "objects")
	if !filepath.IsAbs(objectsDir) || strings.ContainsAny(objectsDir, "\n\r\x00") {
		return ErrGitHubInvalidMemory
	}
	if err := confinedDirectory(objectsDir, false); err != nil {
		return ErrGitHubInvalidMemory
	}

	bareDir, err := os.MkdirTemp("", "stead-memory-push-*")
	if err != nil {
		return ErrGitHubPushFailed
	}
	defer os.RemoveAll(bareDir)

	if err := m.prepareBareDir(ctx, bareDir, objectsDir, revision); err != nil {
		return err
	}

	// Re-verify immediately before transfer to minimize the window in which
	// GitHub visibility or repository identity could change.
	verifiedID, err := privateGitHubID(ctx, repo, lookup)
	if err != nil {
		return err
	}
	if verifiedID != repoID {
		return ErrGitHubRepoIDMismatch
	}
	return push(ctx, bareDir, repo, revision)
}

func (m *Memory) prepareBareDir(ctx context.Context, bareDir, objectsDir, revision string) error {
	initArgs := []string{"init", "--bare", "--quiet"}
	if len(revision) == 64 {
		initArgs = append(initArgs, "--object-format=sha256")
	}
	if _, err := m.runIsolatedGit(ctx, githubLocalGitTimeout, bareDir, "none", nil, nil, initArgs...); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrGitHubTimedOut) {
			return ErrGitHubTimedOut
		}
		return ErrGitHubPushFailed
	}

	altPath := filepath.Join(bareDir, "objects", "info", "alternates")
	if err := os.MkdirAll(filepath.Dir(altPath), 0700); err != nil {
		return ErrGitHubPushFailed
	}
	if err := os.WriteFile(altPath, []byte(objectsDir+"\n"), 0600); err != nil {
		return ErrGitHubPushFailed
	}

	out, err := m.runIsolatedGit(ctx, githubLocalGitTimeout, bareDir, "none", nil, nil, "cat-file", "-t", revision)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrGitHubTimedOut) {
			return ErrGitHubTimedOut
		}
		return ErrGitHubInvalidRevision
	}
	if strings.TrimSpace(string(out)) != "commit" {
		return ErrGitHubInvalidRevision
	}
	return nil
}

func (m *Memory) pushGitHub(ctx context.Context, bareDir, repo, revision string) error {
	ghPath, err := lookupGHPath()
	if err != nil {
		return err
	}
	targetURL := "https://" + githubHost + "/" + repo + ".git"
	return m.pushBareDir(ctx, bareDir, targetURL, revision, "https", githubCredentialConfig(ghPath), githubExtraEnv())
}

func (m *Memory) pushBareDir(
	ctx context.Context,
	bareDir, targetURL, revision, allowedProtocol string,
	extraConfig, extraEnv []string,
) error {
	refspec := revision + ":" + branch
	out, err := m.runIsolatedGit(
		ctx,
		githubPushTimeout,
		bareDir,
		allowedProtocol,
		extraConfig,
		extraEnv,
		"push", "--porcelain", "--", targetURL, refspec,
	)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrGitHubTimedOut) {
			return ErrGitHubTimedOut
		}
		if isNonFastForwardRejection(out) {
			return ErrGitHubPushRejected
		}
		return ErrGitHubPushFailed
	}
	return nil
}

func isNonFastForwardRejection(porcelain []byte) bool {
	for _, line := range strings.Split(string(porcelain), "\n") {
		if !strings.HasPrefix(line, "!\t") {
			continue
		}
		if strings.Contains(line, "[rejected]") &&
			(strings.Contains(line, "non-fast-forward") || strings.Contains(line, "fetch first")) {
			return true
		}
	}
	return false
}

func defaultGitHubLookup(ctx context.Context, repo string) ([]byte, error) {
	if allowed, restricted := os.LookupEnv("GIT_ALLOW_PROTOCOL"); restricted && !strings.Contains(":"+allowed+":", ":https:") {
		return nil, errors.New("HTTPS is disabled by GIT_ALLOW_PROTOCOL")
	}
	ghPath, err := lookupGHPath()
	if err != nil {
		return nil, err
	}
	return ghAPI(ctx, ghPath, repo)
}

func lookupGHPath() (string, error) {
	// launchd does not normally include Homebrew on PATH. Resolve the executable
	// here, not from a path in a copied backup configuration.
	dirs := filepath.SplitList(os.Getenv("PATH"))
	if runtime.GOOS == "darwin" {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	return findGH(dirs)
}

func findGH(dirs []string) (string, error) {
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) || strings.ContainsAny(dir, "\n\r\x00") {
			continue
		}
		if path, err := exec.LookPath(filepath.Join(dir, "gh")); err == nil {
			return path, nil
		}
	}
	return "", ErrGitHubCLINotFound
}

func ghAPI(ctx context.Context, ghPath, repo string) ([]byte, error) {
	if !ValidGitHubRepo(repo) {
		return nil, ErrGitHubInvalidRepo
	}
	out, overflow, err := runBoundedCommand(
		ctx,
		githubLookupTimeout,
		"",
		githubCLIEnv(),
		maxGitHubMetadataBytes,
		ghPath,
		"api", "--hostname", githubHost, "--method", "GET", "repos/"+repo,
	)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, ErrGitHubTimedOut) {
			return nil, ErrGitHubTimedOut
		}
		return nil, ErrGitHubLookupFailed
	}
	if overflow {
		return nil, ErrGitHubInvalidMetadata
	}
	return out, nil
}

func (m *Memory) runIsolatedGit(
	ctx context.Context,
	timeout time.Duration,
	bareDir, allowedProtocol string,
	extraConfig, extraEnv []string,
	args ...string,
) ([]byte, error) {
	fullArgs := []string{
		"-C", bareDir,
		"--git-dir=" + bareDir,
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.attributesFile=/dev/null",
		"-c", "protocol.allow=never",
		"-c", "http.followRedirects=false",
		"-c", "http.proxy=",
		"-c", "http.https://" + githubHost + "/.proxy=",
		"-c", "credential.helper=",
		"-c", "credential.interactive=never",
		"-c", "push.followTags=false",
		"-c", "push.gpgSign=false",
	}
	if allowedProtocol != "" && allowedProtocol != "none" {
		fullArgs = append(fullArgs, "-c", "protocol."+allowedProtocol+".allow=always")
	}
	fullArgs = append(fullArgs, extraConfig...)
	fullArgs = append(fullArgs, args...)

	env := []string{
		"PATH=/usr/bin:/bin",
		"LANG=C",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ASKPASS=",
	}
	if allowedProtocol != "" && allowedProtocol != "none" {
		env = append(env, "GIT_ALLOW_PROTOCOL="+allowedProtocol)
	} else {
		env = append(env, "GIT_ALLOW_PROTOCOL=")
	}
	env = append(env, extraEnv...)

	out, _, err := runBoundedCommand(ctx, timeout, bareDir, env, maxGitPorcelainBytes, m.git, fullArgs...)
	return out, err
}

func githubCredentialConfig(ghPath string) []string {
	return []string{
		"-c", "credential.https://" + githubHost + ".helper=",
		"-c", "credential.https://" + githubHost + ".helper=!" + shellQuote(ghPath) + " auth git-credential",
		"-c", "credential.useHttpPath=false",
	}
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// githubCLIEnv builds a minimal environment for gh without inheriting proxies,
// Git config overrides, or ambient tokens.
func githubCLIEnv() []string {
	return append([]string{"PATH=/usr/bin:/bin", "LANG=C", "LC_ALL=C"}, githubExtraEnv()...)
}

func githubExtraEnv() []string {
	env := []string{
		"GH_PROMPT_DISABLED=1",
		"GH_HOST=" + githubHost,
		"GH_NO_UPDATE_NOTIFIER=1",
		"NO_COLOR=1",
	}
	for _, key := range []string{
		"HOME",
		"USER",
		"LOGNAME",
		"XDG_CONFIG_HOME",
		"XDG_STATE_HOME",
		"XDG_CACHE_HOME",
		"GH_CONFIG_DIR",
		"TMPDIR",
	} {
		if val, ok := os.LookupEnv(key); ok && val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func runBoundedCommand(
	ctx context.Context,
	timeout time.Duration,
	dir string,
	env []string,
	maxStdout int,
	name string,
	args ...string,
) ([]byte, bool, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, name, args...)
	cmd.Dir = dir
	cmd.Env = env
	stdout := &limitedBuffer{limit: maxStdout}
	cmd.Stdout = stdout
	cmd.Stderr = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = time.Second

	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		return nil, false, err
	}
	err := cmd.Wait()
	if ctx.Err() != nil {
		return nil, false, ctx.Err()
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return nil, false, ErrGitHubTimedOut
	}
	return stdout.data, stdout.overflow, err
}

type limitedBuffer struct {
	limit    int
	data     []byte
	overflow bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return len(p), nil
	}
	rem := b.limit - len(b.data)
	if rem > 0 {
		if len(p) <= rem {
			b.data = append(b.data, p...)
		} else {
			b.data = append(b.data, p[:rem]...)
			b.overflow = true
		}
	} else if len(p) > 0 {
		b.overflow = true
	}
	return len(p), nil
}
