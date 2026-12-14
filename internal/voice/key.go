package voice

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// The OpenAI API key for voice is shared by every profile of a root (a
// standalone home is its own root). It is write-only from outside this
// package: callers set, remove or test for it; only readKey returns it. On
// macOS it lives in the login Keychain, elsewhere in <root>/auth/openai-voice-key
// with mode 0600. Neither isolates the key from other processes of the same user.

const (
	keychainService = "dev.stead.voice.openai"
	keyFile         = "openai-voice-key"
)

var (
	// Replaced in tests.
	useKeychain  = runtime.GOOS == "darwin"
	securityTool = "/usr/bin/security"

	// The pattern also keeps the key a single token on the `security -i` line.
	keyPattern = regexp.MustCompile(`^sk-[A-Za-z0-9_-]{16,512}$`)

	errInvalidKey = errors.New("the OpenAI API key must start with sk- and hold only letters, digits, dashes and underscores")
	errNoKey      = errors.New("no OpenAI API key is configured for voice (stead voice set-key)")
)

// Configured reports whether root has a voice key, without reading it.
func Configured(ctx context.Context, root string) (bool, error) {
	if useKeychain {
		account, err := keychainAccount(root)
		if err != nil {
			return false, err
		}
		return keychainFind(ctx, account)
	}
	if err := checkKeyDir(root); err != nil {
		return false, err
	}
	info, err := os.Lstat(keyPath(root))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && info.Mode().Perm()&0077 == 0, nil
}

// SetKey stores key for root, replacing any previous key.
func SetKey(ctx context.Context, root, key string) error {
	if !keyPattern.MatchString(key) {
		return errInvalidKey
	}
	if !useKeychain {
		return writeKeyFile(root, key)
	}
	account, err := keychainAccount(root)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// Interactive mode takes the key on stdin, not argv, and exits 0 even when
	// the command fails, so the item is read back to confirm the write.
	cmd := exec.CommandContext(ctx, securityTool, "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -s %s -a %s -w %s\n", keychainService, account, key))
	if err = cmd.Run(); err != nil {
		return errors.New("Keychain write of the OpenAI voice key failed")
	}
	if stored, err := readKey(ctx, root); err != nil || stored != key {
		return errors.New("Keychain write of the OpenAI voice key could not be confirmed")
	}
	return nil
}

// RemoveKey deletes root's voice key; a missing key is not an error.
func RemoveKey(ctx context.Context, root string) error {
	if !useKeychain {
		if err := checkKeyDir(root); err != nil {
			return err
		}
		if err := os.Remove(keyPath(root)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	account, err := keychainAccount(root)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err = exec.CommandContext(ctx, securityTool, "delete-generic-password", "-s", keychainService, "-a", account).Run()
	if itemNotFound(err) {
		return nil
	}
	if err != nil {
		return errors.New("Keychain removal of the OpenAI voice key failed")
	}
	return nil
}

func readKey(ctx context.Context, root string) (string, error) {
	if !useKeychain {
		return readKeyFile(root)
	}
	account, err := keychainAccount(root)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, securityTool, "find-generic-password", "-s", keychainService, "-a", account, "-w").Output()
	if itemNotFound(err) {
		return "", errNoKey
	}
	if err != nil {
		return "", errors.New("Keychain read of the OpenAI voice key failed")
	}
	key := strings.TrimSpace(string(out))
	if key == "" {
		return "", errNoKey
	}
	return key, nil
}

// keychainAccount is "default" for the normal root ~/.stead, which keeps the
// item the desktop app has always used; any other root gets its own account.
func keychainAccount(root string) (string, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	if home, err := os.UserHomeDir(); err == nil && root == filepath.Join(home, ".stead") {
		return "default", nil
	}
	sum := sha256.Sum256([]byte(root))
	return "root-" + hex.EncodeToString(sum[:8]), nil
}

func keychainFind(ctx context.Context, account string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	err := exec.CommandContext(ctx, securityTool, "find-generic-password", "-s", keychainService, "-a", account).Run()
	if itemNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, errors.New("Keychain lookup of the OpenAI voice key failed")
	}
	return true, nil
}

// itemNotFound is security's exit status 44 (errSecItemNotFound).
func itemNotFound(err error) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == 44
}

func keyPath(root string) string { return filepath.Join(root, "auth", keyFile) }

func checkKeyDir(root string) error {
	info, err := os.Lstat(filepath.Join(root, "auth"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0022 != 0 {
		return errors.New("voice key storage requires a non-symlink auth directory not writable by others")
	}
	return nil
}

func writeKeyFile(root, key string) error {
	dir := filepath.Join(root, "auth")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if err := checkKeyDir(root); err != nil {
		return err
	}
	// CreateTemp makes the file 0600; rename replaces a symlink at the target
	// instead of writing through it.
	tmp, err := os.CreateTemp(dir, "."+keyFile+"-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(key); err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), keyPath(root))
}

func readKeyFile(root string) (string, error) {
	if err := checkKeyDir(root); err != nil {
		return "", err
	}
	f, err := os.OpenFile(keyPath(root), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return "", errNoKey
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return "", errors.New("the OpenAI voice key file must be a private regular file")
	}
	data, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return "", err
	}
	key := string(data)
	if !keyPattern.MatchString(key) {
		return "", errInvalidKey
	}
	return key, nil
}
