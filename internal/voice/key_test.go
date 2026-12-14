package voice

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testKey = "sk-test_0123456789abcdefXYZ"

// fakeKeychain replaces security with a script that keeps items as files in a
// temporary directory and logs every argv; it returns that log.
func fakeKeychain(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "security")
	body := `#!/bin/sh
echo "$*" >> "` + dir + `/argv"
if [ "$1" = -i ]; then
  read -r cmd u s service a account w key
  [ "$cmd $u $s $a $w" = "add-generic-password -U -s -a -w" ] || exit 0
  printf %s "$key" > "` + dir + `/item-$service-$account"
  exit 0
fi
item="` + dir + `/item-$3-$5"
[ -f "$item" ] || exit 44
case "$1" in
find-generic-password) [ "$6" = -w ] && cat "$item" && echo; exit 0 ;;
delete-generic-password) rm "$item" ;;
*) exit 1 ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	previousTool, previousKeychain := securityTool, useKeychain
	securityTool, useKeychain = script, true
	t.Cleanup(func() { securityTool, useKeychain = previousTool, previousKeychain })
	return filepath.Join(dir, "argv")
}

func useFile(t *testing.T) {
	previous := useKeychain
	useKeychain = false
	t.Cleanup(func() { useKeychain = previous })
}

func checkLifecycle(t *testing.T, root string) {
	t.Helper()
	ctx := context.Background()
	if ok, err := Configured(ctx, root); ok || err != nil {
		t.Fatalf("configured before set: %v %v", ok, err)
	}
	if _, err := readKey(ctx, root); err != errNoKey {
		t.Fatalf("read before set: %v", err)
	}
	if err := SetKey(ctx, root, "sk-bad key\n-w other"); err != errInvalidKey || strings.Contains(err.Error(), "bad") {
		t.Fatalf("invalid key: %v", err)
	}
	for _, key := range []string{testKey, testKey + "2"} {
		if err := SetKey(ctx, root, key); err != nil {
			t.Fatal(err)
		}
		if got, err := readKey(ctx, root); got != key || err != nil {
			t.Fatalf("read %q %v", got, err)
		}
	}
	if ok, err := Configured(ctx, root); !ok || err != nil {
		t.Fatalf("configured after set: %v %v", ok, err)
	}
	for range 2 {
		if err := RemoveKey(ctx, root); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := Configured(ctx, root); ok || err != nil {
		t.Fatalf("configured after remove: %v %v", ok, err)
	}
}

func TestKeychainStore(t *testing.T) {
	argv := fakeKeychain(t)
	root := t.TempDir()
	checkLifecycle(t, root)
	log, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	account, _ := keychainAccount(root)
	if strings.Contains(string(log), testKey) || !strings.Contains(string(log), "-a "+account) || account == "default" {
		t.Fatalf("security argv:\n%s", log)
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		t.Fatalf("keychain store wrote under the root: %v", entries)
	}
}

func TestKeychainAccountPerRoot(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	normal, _ := keychainAccount(filepath.Join(home, ".stead"))
	a, _ := keychainAccount(t.TempDir())
	b, _ := keychainAccount(t.TempDir())
	if normal != "default" || a == b || !strings.HasPrefix(a, "root-") {
		t.Fatalf("accounts %q %q %q", normal, a, b)
	}
}

func TestFileStore(t *testing.T) {
	useFile(t)
	root := t.TempDir()
	checkLifecycle(t, root)
	if err := SetKey(context.Background(), root, testKey); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{filepath.Join(root, "auth"): 0700, keyPath(root): 0600} {
		if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != want {
			t.Fatalf("%s: %v %v", path, info.Mode(), err)
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(root, "auth")); len(entries) != 1 {
		t.Fatalf("temporary file left: %v", entries)
	}
}

func TestFileStoreReplacesSymlink(t *testing.T) {
	useFile(t)
	root, elsewhere := t.TempDir(), filepath.Join(t.TempDir(), "target")
	os.WriteFile(elsewhere, []byte("unrelated"), 0600)
	os.Mkdir(filepath.Join(root, "auth"), 0700)
	if err := os.Symlink(elsewhere, keyPath(root)); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey(context.Background(), root); err == nil {
		t.Fatal("read followed a symlink")
	}
	if err := SetKey(context.Background(), root, testKey); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(elsewhere); string(data) != "unrelated" {
		t.Fatalf("write followed a symlink: %q", data)
	}
	if got, err := readKey(context.Background(), root); got != testKey || err != nil {
		t.Fatalf("read %q %v", got, err)
	}
}

func TestFileKeyMustStayUnderRoot(t *testing.T) {
	useFile(t)
	ctx := context.Background()
	root, other := t.TempDir(), t.TempDir()
	if err := SetKey(ctx, other, testKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(other, "auth"), filepath.Join(root, "auth")); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey(ctx, root); err == nil {
		t.Fatal("read from a linked directory")
	}
	if err := RemoveKey(ctx, root); err == nil {
		t.Fatal("removed from a linked directory")
	}
	if err := os.Chmod(keyPath(other), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readKey(ctx, other); err == nil {
		t.Fatal("accepted a world-readable key")
	}
}
