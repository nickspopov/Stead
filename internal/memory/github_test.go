package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestValidGitHubRepo(t *testing.T) {
	valid := []string{
		"a/b",
		"acme/memory",
		"Acme-Org/Memory_Repo.v1",
		"owner123/.dotfiles",
		"a-b/c-d",
		strings.Repeat("a", 39) + "/" + strings.Repeat("b", 100),
	}
	for _, repo := range valid {
		if !ValidGitHubRepo(repo) {
			t.Errorf("ValidGitHubRepo(%q) = false, want true", repo)
		}
	}

	invalid := []string{
		"",
		"owner",
		"owner/",
		"/repo",
		"a/b/c",
		"https://github.com/owner/repo",
		"http://github.com/owner/repo",
		"git@github.com:owner/repo",
		"user:pass@github.com/owner/repo",
		"owner/repo.git",
		"owner/repo.GIT",
		"owner/.",
		"owner/..",
		"-owner/repo",
		"owner-/repo",
		"own_er/repo",
		"own.er/repo",
		"owner/repo?foo=bar",
		"owner/repo#frag",
		" owner/repo",
		"owner/repo ",
		"owner/repo\n",
		"owner/re po",
		"ownér/repo",
		strings.Repeat("a", 40) + "/repo",
		"owner/" + strings.Repeat("b", 101),
	}
	for _, repo := range invalid {
		if ValidGitHubRepo(repo) {
			t.Errorf("ValidGitHubRepo(%q) = true, want false", repo)
		}
	}
}

func TestPrivateGitHubIDValidation(t *testing.T) {
	validJSON := []byte(`{
		"id": 424242,
		"full_name": "acme/memory",
		"private": true,
		"visibility": "private",
		"archived": false,
		"disabled": false,
		"permissions": {"push": true}
	}`)

	id, err := privateGitHubID(context.Background(), "acme/memory", func(ctx context.Context, repo string) ([]byte, error) {
		return validJSON, nil
	})
	if err != nil {
		t.Fatalf("privateGitHubID valid: %v", err)
	}
	if id != 424242 {
		t.Fatalf("id = %d, want 424242", id)
	}

	cases := []struct {
		name    string
		repo    string
		payload string
		wantErr error
	}{
		{
			name:    "malformed repo skips lookup",
			repo:    "https://github.com/acme/memory",
			wantErr: ErrGitHubInvalidRepo,
		},
		{
			name:    "public repo",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":false,"visibility":"public","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoNotPrivate,
		},
		{
			name:    "private true but visibility public",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"public","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoNotPrivate,
		},
		{
			name:    "internal visibility rejected",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"internal","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoNotPrivate,
		},
		{
			name:    "private false but visibility private",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":false,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoNotPrivate,
		},
		{
			name:    "full_name mismatch",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"other/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoMismatch,
		},
		{
			name:    "full_name case mismatch",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"Acme/Memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoMismatch,
		},
		{
			name:    "archived repo",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","archived":true,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoArchived,
		},
		{
			name:    "disabled repo",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":true,"permissions":{"push":true}}`,
			wantErr: ErrGitHubRepoDisabled,
		},
		{
			name:    "no push permission",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":false}}`,
			wantErr: ErrGitHubNoPushPermission,
		},
		{
			name:    "missing archived field is ambiguous",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubInvalidMetadata,
		},
		{
			name:    "missing disabled field is ambiguous",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubInvalidMetadata,
		},
		{
			name:    "missing permissions field is ambiguous",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false}`,
			wantErr: ErrGitHubInvalidMetadata,
		},
		{
			name:    "non-positive id",
			repo:    "acme/memory",
			payload: `{"id":0,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubInvalidMetadata,
		},
		{
			name:    "negative id",
			repo:    "acme/memory",
			payload: `{"id":-5,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`,
			wantErr: ErrGitHubInvalidMetadata,
		},
		{
			name:    "malformed json",
			repo:    "acme/memory",
			payload: `{not-json`,
			wantErr: ErrGitHubInvalidMetadata,
		},
		{
			name:    "trailing json object",
			repo:    "acme/memory",
			payload: `{"id":1,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}{"extra":1}`,
			wantErr: ErrGitHubInvalidMetadata,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			_, err := privateGitHubID(context.Background(), tc.repo, func(ctx context.Context, repo string) ([]byte, error) {
				called = true
				return []byte(tc.payload), nil
			})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == ErrGitHubInvalidRepo && called {
				t.Fatal("lookup was called for invalid repo")
			}
		})
	}
}

func TestGHAPISubprocessIsolationScrubbingAndCancellation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:9")
	t.Setenv("ALL_PROXY", "http://127.0.0.1:9")
	t.Setenv("GH_TOKEN", "synthetic-only")
	t.Setenv("GITHUB_TOKEN", "synthetic-only")
	t.Setenv("GIT_CONFIG_PARAMETERS", "'url.http://evil.invalid.insteadOf=https://github.com'")

	t.Run("argv and clean env", func(t *testing.T) {
		scriptDir := t.TempDir()
		argsFile := filepath.Join(scriptDir, "args.txt")
		envFile := filepath.Join(scriptDir, "env.txt")
		script := filepath.Join(scriptDir, "fake-gh")
		body := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > %q
env > %q
printf '{"id":7,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}'
`, argsFile, envFile)
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}

		out, err := ghAPI(context.Background(), script, "acme/memory")
		if err != nil {
			t.Fatalf("ghAPI: %v", err)
		}
		id, err := parseGitHubRepoMetadata("acme/memory", out)
		if err != nil || id != 7 {
			t.Fatalf("parseGitHubRepoMetadata = (%d, %v), want (7, nil)", id, err)
		}

		gotArgs, err := os.ReadFile(argsFile)
		if err != nil {
			t.Fatal(err)
		}
		wantArgs := "api\n--hostname\ngithub.com\n--method\nGET\nrepos/acme/memory\n"
		if string(gotArgs) != wantArgs {
			t.Fatalf("args = %q, want %q", string(gotArgs), wantArgs)
		}

		gotEnvBytes, err := os.ReadFile(envFile)
		if err != nil {
			t.Fatal(err)
		}
		gotEnv := string(gotEnvBytes)
		for _, forbidden := range []string{"HTTP_PROXY=", "HTTPS_PROXY=", "ALL_PROXY=", "GH_TOKEN=", "GITHUB_TOKEN=", "GIT_CONFIG_PARAMETERS="} {
			if strings.Contains(gotEnv, forbidden) {
				t.Errorf("leaked forbidden env var %q in gh subprocess", forbidden)
			}
		}
		for _, required := range []string{"GH_PROMPT_DISABLED=1", "GH_HOST=github.com"} {
			if !strings.Contains(gotEnv, required) {
				t.Errorf("missing required env var %q in gh subprocess", required)
			}
		}
	})

	t.Run("stderr secret never exposed", func(t *testing.T) {
		script := filepath.Join(t.TempDir(), "fake-gh-fail")
		body := "#!/bin/sh\necho 'synthetic-stderr_stderr_leak_12345' >&2\nexit 1\n"
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
		_, err := ghAPI(context.Background(), script, "acme/memory")
		if !errors.Is(err, ErrGitHubLookupFailed) {
			t.Fatalf("err = %v, want %v", err, ErrGitHubLookupFailed)
		}
		if strings.Contains(err.Error(), "synthetic-stderr") {
			t.Fatalf("error leaked stderr: %q", err.Error())
		}
	})

	t.Run("cancellation kills subprocess tree", func(t *testing.T) {
		dir := t.TempDir()
		pidFile := filepath.Join(dir, "child.pid")
		script := filepath.Join(dir, "fake-gh-hang")
		body := fmt.Sprintf("#!/bin/sh\nsleep 60 &\necho $! > %q\nwait\n", pidFile)
		if err := os.WriteFile(script, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			_, err := ghAPI(ctx, script, "acme/memory")
			done <- err
		}()

		var childPID int
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			data, err := os.ReadFile(pidFile)
			if err == nil && len(bytes.TrimSpace(data)) > 0 {
				pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
				if convErr == nil && pid > 0 {
					childPID = pid
					break
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if childPID == 0 {
			cancel()
			t.Fatal("child process did not write pid file in time")
		}

		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("err = %v, want context.Canceled", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("ghAPI did not exit promptly after cancel")
		}

		killDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(killDeadline) {
			if err := syscall.Kill(childPID, 0); errors.Is(err, syscall.ESRCH) {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("child process %d survived process-group cancellation", childPID)
	})
}

func TestPushPrivateGitHubLocalBareRemote(t *testing.T) {
	isolateTestEnv(t)

	m := newSyntheticMemory(t)
	ctx := context.Background()
	rev1, err := m.WriteAt(ctx, mustRevision(t, m), "notes.md", "# Synthetic Note\n\nAlpha.\n", "add note 1")
	if err != nil {
		t.Fatalf("WriteAt rev1: %v", err)
	}
	rev2, err := m.WriteAt(ctx, rev1, "notes.md", "# Synthetic Note\n\nBeta.\n", "add note 2")
	if err != nil {
		t.Fatalf("WriteAt rev2: %v", err)
	}

	remoteDir := initBareTempRepo(t)
	const repoName = "acme/memory"
	const repoID int64 = 1001

	metaJSON := []byte(`{"id":1001,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`)
	lookup := func(ctx context.Context, repo string) ([]byte, error) {
		return metaJSON, nil
	}
	pushLocal := localFilePushHelper(m, remoteDir)

	// Push exact rev1 even though local HEAD is rev2.
	if err := m.pushPrivateGitHub(ctx, repoName, repoID, rev1, lookup, pushLocal); err != nil {
		t.Fatalf("push rev1: %v", err)
	}
	if got := bareRepoRef(t, remoteDir, "refs/heads/main"); got != rev1 {
		t.Fatalf("remote main = %q, want %q", got, rev1)
	}

	// Fast-forward push to rev2.
	if err := m.pushPrivateGitHub(ctx, repoName, repoID, rev2, lookup, pushLocal); err != nil {
		t.Fatalf("push rev2: %v", err)
	}
	if got := bareRepoRef(t, remoteDir, "refs/heads/main"); got != rev2 {
		t.Fatalf("remote main = %q, want %q", got, rev2)
	}
}

func TestPushPrivateGitHubRefusesPrivateToPublicAndIdentityChange(t *testing.T) {
	isolateTestEnv(t)

	m := newSyntheticMemory(t)
	ctx := context.Background()
	rev1 := mustRevision(t, m)
	rev2, err := m.WriteAt(ctx, rev1, "notes.md", "# Synthetic\n\nSecond.\n", "second")
	if err != nil {
		t.Fatalf("WriteAt: %v", err)
	}

	remoteDir := initBareTempRepo(t)
	pushLocal := localFilePushHelper(m, remoteDir)

	// First push succeeds while private.
	privateLookup := func(ctx context.Context, repo string) ([]byte, error) {
		return []byte(`{"id":555,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`), nil
	}
	if err := m.pushPrivateGitHub(ctx, "acme/memory", 555, rev1, privateLookup, pushLocal); err != nil {
		t.Fatalf("initial push: %v", err)
	}

	// Flip private -> public: must refuse and leave remote at rev1.
	publicLookup := func(ctx context.Context, repo string) ([]byte, error) {
		return []byte(`{"id":555,"full_name":"acme/memory","private":false,"visibility":"public","archived":false,"disabled":false,"permissions":{"push":true}}`), nil
	}
	err = m.pushPrivateGitHub(ctx, "acme/memory", 555, rev2, publicLookup, pushLocal)
	if !errors.Is(err, ErrGitHubRepoNotPrivate) {
		t.Fatalf("private->public err = %v, want %v", err, ErrGitHubRepoNotPrivate)
	}
	if got := bareRepoRef(t, remoteDir, "refs/heads/main"); got != rev1 {
		t.Fatalf("remote changed after public refusal: got %q, want %q", got, rev1)
	}

	// Changed numeric ID: must refuse and leave remote at rev1.
	changedIDLookup := func(ctx context.Context, repo string) ([]byte, error) {
		return []byte(`{"id":999,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`), nil
	}
	err = m.pushPrivateGitHub(ctx, "acme/memory", 555, rev2, changedIDLookup, pushLocal)
	if !errors.Is(err, ErrGitHubRepoIDMismatch) {
		t.Fatalf("changed ID err = %v, want %v", err, ErrGitHubRepoIDMismatch)
	}
	if got := bareRepoRef(t, remoteDir, "refs/heads/main"); got != rev1 {
		t.Fatalf("remote changed after ID mismatch: got %q, want %q", got, rev1)
	}

	// Changed full_name: must refuse and leave remote at rev1.
	renamedLookup := func(ctx context.Context, repo string) ([]byte, error) {
		return []byte(`{"id":555,"full_name":"acme/renamed","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`), nil
	}
	err = m.pushPrivateGitHub(ctx, "acme/memory", 555, rev2, renamedLookup, pushLocal)
	if !errors.Is(err, ErrGitHubRepoMismatch) {
		t.Fatalf("changed full_name err = %v, want %v", err, ErrGitHubRepoMismatch)
	}
	if got := bareRepoRef(t, remoteDir, "refs/heads/main"); got != rev1 {
		t.Fatalf("remote changed after name mismatch: got %q, want %q", got, rev1)
	}
}

func TestPushPrivateGitHubDivergentBareRejected(t *testing.T) {
	isolateTestEnv(t)

	m1 := newSyntheticMemory(t)
	m2 := newSyntheticMemory(t)
	ctx := context.Background()

	rev1, err := m1.WriteAt(ctx, mustRevision(t, m1), "a.md", "# A\n\nOne.\n", "commit from m1")
	if err != nil {
		t.Fatalf("m1 WriteAt: %v", err)
	}
	rev2, err := m2.WriteAt(ctx, mustRevision(t, m2), "b.md", "# B\n\nTwo.\n", "unrelated commit from m2")
	if err != nil {
		t.Fatalf("m2 WriteAt: %v", err)
	}

	remoteDir := initBareTempRepo(t)
	lookup := func(ctx context.Context, repo string) ([]byte, error) {
		return []byte(`{"id":88,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`), nil
	}

	if err := m1.pushPrivateGitHub(ctx, "acme/memory", 88, rev1, lookup, localFilePushHelper(m1, remoteDir)); err != nil {
		t.Fatalf("m1 push: %v", err)
	}

	err = m2.pushPrivateGitHub(ctx, "acme/memory", 88, rev2, lookup, localFilePushHelper(m2, remoteDir))
	if !errors.Is(err, ErrGitHubPushRejected) {
		t.Fatalf("divergent push err = %v, want %v", err, ErrGitHubPushRejected)
	}
	if got := bareRepoRef(t, remoteDir, "refs/heads/main"); got != rev1 {
		t.Fatalf("divergent push overwrote remote main: got %q, want %q", got, rev1)
	}
}

func TestPushPrivateGitHubIgnoresHostileGitConfigHooksTagsAndBranches(t *testing.T) {
	isolateTestEnv(t)

	m := newSyntheticMemory(t)
	ctx := context.Background()
	rev, err := m.WriteAt(ctx, mustRevision(t, m), "notes.md", "# Synthetic\n\nClean.\n", "clean commit")
	if err != nil {
		t.Fatalf("WriteAt: %v", err)
	}

	goodRemote := initBareTempRepo(t)
	evilRemote := initBareTempRepo(t)

	// Plant hostile hooks, config rewrites, extra branches, and tags in the
	// local memory repo and in the isolated temp HOME/.gitconfig.
	hookMarker := filepath.Join(t.TempDir(), "hook-ran")
	evilHooksDir := filepath.Join(t.TempDir(), "evil-hooks")
	if err := os.MkdirAll(evilHooksDir, 0700); err != nil {
		t.Fatal(err)
	}
	hookScript := fmt.Sprintf("#!/bin/sh\necho pwned > %q\nexit 1\n", hookMarker)
	if err := os.WriteFile(filepath.Join(evilHooksDir, "pre-push"), []byte(hookScript), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.root, ".git", "hooks"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.root, ".git", "hooks", "pre-push"), []byte(hookScript), 0700); err != nil {
		t.Fatal(err)
	}

	hostileConfig := fmt.Sprintf(`
[url "file://%s"]
	insteadOf = file://%s
[remote "origin"]
	url = file://%s
	pushurl = file://%s
[core]
	hooksPath = %s
[push]
	followTags = true
[http]
	proxy = http://127.0.0.1:9
`, evilRemote, goodRemote, evilRemote, evilRemote, evilHooksDir)

	localConfigPath := filepath.Join(m.root, ".git", "config")
	existing, err := os.ReadFile(localConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localConfigPath, append(existing, []byte(hostileConfig)...), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".gitconfig"), []byte(hostileConfig), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_PARAMETERS", fmt.Sprintf("'url.file://%s.insteadOf=file://%s'", evilRemote, goodRemote))
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:9")

	// Add an extra branch and tag in the local memory repo.
	if _, err := m.command(ctx, nil, nil, "branch", "other", rev); err != nil {
		t.Fatalf("create extra branch: %v", err)
	}
	if _, err := m.command(ctx, nil, nil, "tag", "v1", rev); err != nil {
		t.Fatalf("create tag: %v", err)
	}

	lookup := func(ctx context.Context, repo string) ([]byte, error) {
		return []byte(`{"id":321,"full_name":"acme/memory","private":true,"visibility":"private","archived":false,"disabled":false,"permissions":{"push":true}}`), nil
	}

	if err := m.pushPrivateGitHub(ctx, "acme/memory", 321, rev, lookup, localFilePushHelper(m, goodRemote)); err != nil {
		t.Fatalf("push with hostile config: %v", err)
	}

	if _, err := os.Stat(hookMarker); !os.IsNotExist(err) {
		t.Fatal("hostile pre-push hook executed")
	}
	if got := bareRepoRef(t, evilRemote, "refs/heads/main"); got != "" {
		t.Fatalf("push was redirected to evil remote: %q", got)
	}
	if got := bareRepoRef(t, goodRemote, "refs/heads/main"); got != rev {
		t.Fatalf("good remote main = %q, want %q", got, rev)
	}
	refs := bareRepoAllRefs(t, goodRemote)
	if len(refs) != 1 || refs[0] != "refs/heads/main" {
		t.Fatalf("good remote refs = %v, want only [refs/heads/main]", refs)
	}
}

func TestPushPrivateGitHubMalformedInputsAndCancellation(t *testing.T) {
	isolateTestEnv(t)

	m := newSyntheticMemory(t)
	ctx := context.Background()
	rev := mustRevision(t, m)

	// Get a tree SHA (valid hex, not a commit).
	treeSHA, err := m.command(ctx, nil, nil, "rev-parse", rev+"^{tree}")
	if err != nil {
		t.Fatalf("rev-parse tree: %v", err)
	}
	treeSHA = strings.TrimSpace(treeSHA)

	neverCalledLookup := func(ctx context.Context, repo string) ([]byte, error) {
		t.Fatal("lookup should not be called on invalid input")
		return nil, nil
	}
	neverCalledPush := func(ctx context.Context, bareDir, repo, revision string) error {
		t.Fatal("push should not be called on invalid input")
		return nil
	}

	cases := []struct {
		name     string
		mem      *Memory
		repo     string
		repoID   int64
		revision string
		wantErr  error
	}{
		{"nil memory", nil, "acme/memory", 1, rev, ErrGitHubInvalidMemory},
		{"invalid repo URL", m, "https://github.com/acme/memory", 1, rev, ErrGitHubInvalidRepo},
		{"zero repoID", m, "acme/memory", 0, rev, ErrGitHubInvalidRepoID},
		{"negative repoID", m, "acme/memory", -9, rev, ErrGitHubInvalidRepoID},
		{"invalid revision syntax", m, "acme/memory", 1, "main", ErrGitHubInvalidRevision},
		{"nonexistent revision", m, "acme/memory", 1, strings.Repeat("a", 40), ErrGitHubInvalidRevision},
		{"tree SHA instead of commit", m, "acme/memory", 1, treeSHA, ErrGitHubInvalidRevision},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.mem.pushPrivateGitHub(ctx, tc.repo, tc.repoID, tc.revision, neverCalledLookup, neverCalledPush)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}

	t.Run("cancelled context before push", func(t *testing.T) {
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		err := m.pushPrivateGitHub(cctx, "acme/memory", 1, rev, neverCalledLookup, neverCalledPush)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})
}

func isolateTestEnv(t *testing.T) {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("HOME", filepath.Join(tmp, "home"))
	t.Setenv("STEAD_HOME", filepath.Join(tmp, "stead-home"))
	t.Setenv("STEAD_ROOT", filepath.Join(tmp, "stead-root"))
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_SYSTEM", "/dev/null")
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	if err := os.MkdirAll(filepath.Join(tmp, "home"), 0700); err != nil {
		t.Fatal(err)
	}
}

func newSyntheticMemory(t *testing.T) *Memory {
	t.Helper()
	m, err := Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := m.Init(context.Background()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	return m
}

func mustRevision(t *testing.T, m *Memory) string {
	t.Helper()
	rev, err := m.Revision(context.Background())
	if err != nil {
		t.Fatalf("Revision: %v", err)
	}
	return rev
}

func initBareTempRepo(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.git")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, dir, "init", "--bare", "--quiet")
	return dir
}

func localFilePushHelper(m *Memory, remoteBareDir string) githubPushFunc {
	return func(ctx context.Context, bareDir, repo, revision string) error {
		return m.pushBareDir(ctx, bareDir, "file://"+remoteBareDir, revision, "file", nil, nil)
	}
}

func bareRepoRef(t *testing.T, bareDir, ref string) string {
	t.Helper()
	out, err := runTestGitAllowFail(bareDir, "rev-parse", "--verify", "--quiet", ref)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func bareRepoAllRefs(t *testing.T, bareDir string) []string {
	t.Helper()
	out := strings.TrimSpace(runTestGit(t, bareDir, "for-each-ref", "--format=%(refname)"))
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runTestGitAllowFail(dir, args...)
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return out
}

func runTestGitAllowFail(dir string, args ...string) (string, error) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	cmd := exec.Command(gitPath, append([]string{"-C", dir, "--git-dir=" + dir}, args...)...)
	cmd.Env = []string{
		"PATH=/usr/bin:/bin",
		"LANG=C",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ALLOW_PROTOCOL=file",
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestGitHubCLIPathForBackgroundService(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "gh")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if found, err := findGH(append(filepath.SplitList(os.Getenv("PATH")), dir)); err != nil || found != exe {
		t.Fatalf("service lookup: %q, %v", found, err)
	}
	t.Setenv("GIT_ALLOW_PROTOCOL", "file")
	if _, err := PrivateGitHubID(t.Context(), "example/test"); err == nil || !strings.Contains(err.Error(), "GIT_ALLOW_PROTOCOL") {
		t.Fatal("expected offline mode to block lookup")
	}
}
