package boardfiles

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// readMedia reads a media file whole; between runs after each piece.
func readMedia(f *Folder, path string, between func()) (data []byte, kind string, err error) {
	var version string
	for {
		m, err := f.ReadMedia(path, int64(len(data)), version)
		if err != nil {
			return data, kind, err
		}
		data, kind, version = append(data, m.Piece...), m.Type, m.Version
		if int64(len(data)) >= m.Size {
			return data, kind, nil
		}
		if between != nil {
			between()
		}
	}
}

func TestMediaPathsCannotLeaveTheFolder(t *testing.T) {
	dir, _, f := granted(t)
	write(t, filepath.Join(filepath.Dir(dir), "secret.png"), "secret")
	write(t, filepath.Join(dir, ".hidden.png"), "secret")
	write(t, filepath.Join(dir, ".git", "x.png"), "secret")
	write(t, filepath.Join(dir, "sub", "in.png"), "inside")
	if err := os.Mkdir(filepath.Join(dir, "folder.png"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"out.png": "../secret.png", "up": "..", "same.png": "sub/in.png", "insub": "sub"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe.png"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "..", "../secret.png", "sub/../../secret.png", dir + "/sub/in.png", "./sub/in.png", "sub//in.png", ".hidden.png", ".git/x.png", "\u200c.hidden.png",
		"sub/in\x00.png", "out.png", "up/secret.png", "same.png", "insub/in.png", "pipe.png", "folder.png", "none.png"} {
		if data, _, err := readMedia(f, path, nil); err == nil {
			t.Errorf("read %q: %q", path, data)
		}
		if path == "none.png" {
			continue
		}
		if _, err := f.CreatePicture(path, []byte("x"), allowed); err == nil {
			t.Errorf("created %q", path)
		}
	}
	if data, kind, err := readMedia(f, "sub/in.png", nil); err != nil || string(data) != "inside" || kind != "image/png" {
		t.Errorf("%q %q %v", data, kind, err)
	}
	if data, _ := os.ReadFile(filepath.Join(filepath.Dir(dir), "secret.png")); string(data) != "secret" {
		t.Errorf("outside file changed: %q", data)
	}
}

func TestMediaKindsAndBounds(t *testing.T) {
	dir, _, f := granted(t)
	write(t, filepath.Join(dir, "page.html"), "<script>")
	write(t, filepath.Join(dir, "png"), "x")
	write(t, filepath.Join(dir, "empty.png"), "")
	for _, path := range []string{"a.md", "page.html", "png"} {
		if _, _, err := readMedia(f, path, nil); code(err) != NotMedia {
			t.Errorf("%s: %v", path, err)
		}
	}
	if data, _, err := readMedia(f, "empty.png", nil); err != nil || len(data) != 0 {
		t.Errorf("empty: %q %v", data, err)
	}
	for name, size := range map[string]int64{"p.JPG": MaxPictureBytes, "v.mov": MaxPlayedBytes, "s.m4a": MaxPlayedBytes} {
		path := filepath.Join(dir, name)
		write(t, path, "")
		if err := os.Truncate(path, size); err != nil { // takes no space on the disk
			t.Fatal(err)
		}
		m, err := f.ReadMedia(name, 0, "")
		if err != nil || m.Size != size || len(m.Piece) != MediaPieceBytes {
			t.Fatalf("%s at its limit: %v", name, err)
		}
		if last, err := f.ReadMedia(name, size-1, m.Version); err != nil || len(last.Piece) != 1 {
			t.Errorf("%s, the last byte: %d, %v", name, len(last.Piece), err)
		}
		for _, offset := range []int64{-1, size + 1} {
			if _, err := f.ReadMedia(name, offset, m.Version); code(err) != Invalid {
				t.Errorf("%s from %d: %v", name, offset, err)
			}
		}
		if _, err := f.ReadMedia(name, 1, ""); code(err) != Conflict {
			t.Errorf("%s, a later piece of an unknown version: %v", name, err)
		}
		if err := os.Truncate(path, size+1); err != nil {
			t.Fatal(err)
		}
		if _, err := f.ReadMedia(name, 0, ""); code(err) != TooLarge {
			t.Errorf("%s over its limit: %v", name, err)
		}
	}
}

func TestMediaThatChangesWhileItIsReadIsNotComplete(t *testing.T) {
	dir, _, f := granted(t)
	content := strings.Repeat("0123456789abcdef", (2*MediaPieceBytes+MediaPieceBytes/2)/16)
	path := filepath.Join(dir, "sub", "v.mp4")
	for name, change := range map[string]func() error{
		"nothing": func() error { return nil },
		"grows":   func() error { return os.Truncate(path, int64(len(content)+1)) },
		"shrinks": func() error { return os.Truncate(path, MediaPieceBytes) },
		"other content": func() error {
			return errors.Join(os.WriteFile(path, []byte(strings.Repeat("x", len(content))), 0o644), os.Chtimes(path, time.Time{}, time.Now().Add(time.Hour)))
		},
		"another file": func() error {
			return errors.Join(os.Rename(path, path+".old"), os.WriteFile(path, []byte(content), 0o644))
		},
		"its folder moves out":     func() error { return os.Rename(filepath.Dir(path), filepath.Join(filepath.Dir(dir), "moved")) },
		"the granted folder moves": func() error { return os.Rename(dir, dir+"2") },
	} {
		write(t, path, content)
		once := false
		data, _, err := readMedia(f, "sub/v.mp4", func() {
			if !once {
				once = true
				if err := change(); err != nil {
					t.Fatal(err)
				}
			}
		})
		if name == "nothing" {
			if err != nil || string(data) != content {
				t.Fatalf("%d bytes, %v", len(data), err)
			}
			continue
		}
		if !slices.Contains([]string{Conflict, NotFound, Unavailable}, code(err)) || len(data) >= len(content) {
			t.Errorf("%s: %d of %d bytes, %v", name, len(data), len(content), err)
		}
		os.Rename(dir+"2", dir)
		os.RemoveAll(filepath.Join(filepath.Dir(dir), "moved"))
	}
}

func TestNewPictures(t *testing.T) {
	dir, _, f := granted(t)
	data := []byte("\x89PNG\x00\xff")
	if _, err := f.CreatePicture("new/shot.png", data, allowed); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "new", "shot.png")); !bytes.Equal(got, data) {
		t.Errorf("stored %q", got)
	}
	if _, err := f.CreatePicture("new/shot.png", []byte("other"), allowed); code(err) != Exists {
		t.Errorf("second file of the name: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "new", "shot.png")); !bytes.Equal(got, data) {
		t.Errorf("overwritten with %q", got)
	}
	for _, path := range []string{"note.md", "run.command", "page.html", "film.mp4", "sound.mp3", "png"} {
		if _, err := f.CreatePicture(path, data, allowed); code(err) != NotMedia {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, err := f.CreatePicture("big.png", make([]byte, MaxNewPictureBytes+1), allowed); code(err) != TooLarge {
		t.Error(err)
	}
	if _, err := f.CreatePicture("late.png", data, func(func() error) error { return &Error{NoAccess, "revoked"} }); code(err) != NoAccess {
		t.Error(err)
	}
	filepath.WalkDir(dir, func(path string, _ os.DirEntry, _ error) error {
		if strings.Contains(path, ".tmp") || strings.HasSuffix(path, "late.png") || strings.HasSuffix(path, "big.png") {
			t.Errorf("left behind: %s", path)
		}
		return nil
	})
}
