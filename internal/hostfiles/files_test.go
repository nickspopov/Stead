package hostfiles

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T, name, content string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return path
}
func content(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestEditExactUniqueAtomicMode(t *testing.T) {
	path := fixture(t, "script", "prefix\nold\nsuffix\n", 0751)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Edit(path, "old", "new Ω")
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if result.Replacements != 1 || content(t, path) != "prefix\nnew Ω\nsuffix\n" {
		t.Fatalf("unexpected edit: %+v", result)
	}
	if after.Mode() != before.Mode() {
		t.Fatalf("mode changed: %v -> %v", before.Mode(), after.Mode())
	}
	if os.SameFile(before, after) {
		t.Fatal("edit was not an atomic inode replacement")
	}
	leftovers, err := filepath.Glob(filepath.Join(filepath.Dir(path), ".stead-file-*"))
	if err != nil || len(leftovers) != 0 {
		t.Fatalf("temporary files leaked: %v %v", leftovers, err)
	}
}
func TestEditFailuresLeaveOriginal(t *testing.T) {
	path := fixture(t, "text", "old old\n", 0640)
	for _, pair := range [][2]string{{"old", "new"}, {"missing", "new"}, {"", "new"}, {"old", "\x00"}} {
		if _, err := Edit(path, pair[0], pair[1]); err == nil {
			t.Fatalf("expected rejection: %q", pair)
		}
		if got := content(t, path); got != "old old\n" {
			t.Fatalf("failed edit modified file: %q", got)
		}
	}
	data, info, err := readText(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := replace(path, data, info.Mode(), info); err == nil {
		t.Fatal("stale replacement accepted")
	}
	if content(t, path) != "changed" {
		t.Fatal("stale replacement lost concurrent edit")
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".stead-file-*"))
	if len(leftovers) != 0 {
		t.Fatalf("failed replacement leaked %v", leftovers)
	}
}
func TestWriteRequiresExplicitOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new")
	if _, err := Write(path, "first", false); err != nil {
		t.Fatal(err)
	}
	if _, err := Write(path, "second", false); err == nil {
		t.Fatal("overwrote existing file")
	}
	if content(t, path) != "first" {
		t.Fatal("overwrite rejection changed file")
	}
	if _, err := Write(path, "second", true); err != nil {
		t.Fatal(err)
	}
	if content(t, path) != "second" {
		t.Fatal("explicit overwrite failed")
	}
	if _, err := Write(filepath.Join(t.TempDir(), "absent", "file"), "x", false); err == nil {
		t.Fatal("silently created parent directory")
	}
}
func TestBinaryAndSymlinkRejections(t *testing.T) {
	for _, raw := range []string{"binary\x00data", string([]byte{0xff, 0xfe})} {
		path := fixture(t, "binary", raw, 0600)
		if _, err := Read(path, ReadOptions{}); !errors.Is(err, ErrBinary) {
			t.Fatalf("read binary: %v", err)
		}
		if _, err := Edit(path, "data", "new"); !errors.Is(err, ErrBinary) {
			t.Fatalf("edit binary: %v", err)
		}
		if _, err := Search(path, "data", SearchOptions{}); !errors.Is(err, ErrBinary) {
			t.Fatalf("search binary: %v", err)
		}
	}
	path := fixture(t, "target", "untouched", 0600)
	link := filepath.Join(filepath.Dir(path), "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(link, ReadOptions{}); err == nil {
		t.Fatal("read followed final symlink")
	}
	if _, err := Edit(link, "untouched", "changed"); err == nil {
		t.Fatal("edit followed final symlink")
	}
	if _, err := Write(link, "changed", true); err == nil {
		t.Fatal("write followed final symlink")
	}
	if content(t, path) != "untouched" {
		t.Fatal("symlink target changed")
	}
}
func TestReadPaginationAndBounds(t *testing.T) {
	path := fixture(t, "text", "one\ntwo\nthree", 0600)
	got, err := Read(path, ReadOptions{Offset: 1, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got.Content != "two\n" || got.NextOffset != 2 || got.TotalLines != 3 || !got.Truncated {
		t.Fatalf("bad page %+v", got)
	}
	got, err = Read(path, ReadOptions{Offset: 99})
	if err != nil || got.Content != "" || got.Truncated {
		t.Fatalf("past end %+v %v", got, err)
	}
	if _, err := Read(path, ReadOptions{Offset: -1}); err == nil {
		t.Fatal("negative offset accepted")
	}
	huge := fixture(t, "long-line", strings.Repeat("x", MaxReadBytes+1), 0600)
	if _, err := Read(huge, ReadOptions{}); err == nil {
		t.Fatal("unbounded read output")
	}
}
func TestListAndSearchStablePages(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"b.txt": "needle\nNEEDLE\n", "a.txt": "literal [x]\nneedle\n", "binary": "\x00needle"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "deep"), []byte("needle\n"), 0600); err != nil {
		t.Fatal(err)
	}
	listed, err := List(dir, ListOptions{Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Entries) != 1 || listed.Entries[0].Name != "a.txt" || !listed.Truncated || listed.NextOffset != 1 {
		t.Fatalf("bad listing %+v", listed)
	}
	first, err := Search(dir, "needle", SearchOptions{Limit: 1, IgnoreCase: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Matches) != 1 || first.Matches[0].Line != 2 || !first.Truncated {
		t.Fatalf("bad search page %+v", first)
	}
	second, err := Search(dir, "needle", SearchOptions{Offset: first.NextOffset, Limit: 10, IgnoreCase: true, Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Matches) != 3 || len(second.Issues) != 1 {
		t.Fatalf("bad recursive search %+v", second)
	}
	literal, err := Search(dir, "[x]", SearchOptions{})
	if err != nil || len(literal.Matches) != 1 {
		t.Fatalf("literal search %+v %v", literal, err)
	}
	regex, err := Search(dir, "^NEE.*", SearchOptions{Regex: true})
	if err != nil || len(regex.Matches) != 1 {
		t.Fatalf("regex search %+v %v", regex, err)
	}
	if _, err := Search(dir, "[", SearchOptions{Regex: true}); err == nil {
		t.Fatal("invalid regex accepted")
	}
}
func TestSearchUTF8SnippetBound(t *testing.T) {
	path := fixture(t, "text", strings.Repeat("🙂", 2000)+"needle", 0600)
	got, err := Search(path, "needle", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Matches) != 1 || len(got.Matches[0].Text) > MaxMatchBytes || !got.Matches[0].Truncated || !strings.Contains(got.Matches[0].Text, "needle") {
		t.Fatalf("bad bounded snippet %+v", got)
	}
}

func imageFixture(t *testing.T, format string) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&buf, img)
	case "jpeg":
		err = jpeg.Encode(&buf, img, nil)
	case "gif":
		err = gif.Encode(&buf, img, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "misleading.txt")
	if err := os.WriteFile(path, buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestAttachImagesActualBytesAndMIME(t *testing.T) {
	for _, format := range []string{"png", "jpeg", "gif"} {
		t.Run(format, func(t *testing.T) {
			path := imageFixture(t, format)
			images, err := AttachImages(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(images) != 1 || images[0].MIME != "image/"+format || images[0].Width != 3 || images[0].Height != 2 || len(images[0].Data) == 0 {
				t.Fatalf("bad image metadata %+v", images)
			}
			raw, err := json.Marshal(images[0])
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(raw, []byte("data")) {
				t.Fatalf("image bytes leaked into text JSON %s", raw)
			}
			if !bytes.Equal(images[0].Data, []byte(content(t, path))) {
				t.Fatal("image bytes changed")
			}
		})
	}
}
func TestAttachWebP(t *testing.T) {
	data, err := base64.StdEncoding.DecodeString("UklGRiIAAABXRUJQVlA4IBYAAAAwAQCdASoBAAEADsD+JaQAA3AAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "webp")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	images, err := AttachImages(path)
	if err != nil {
		t.Fatal(err)
	}
	if images[0].MIME != "image/webp" || images[0].Width != 1 || images[0].Height != 1 {
		t.Fatalf("bad WebP %+v", images)
	}
}
func TestAttachRejectsInvalidCorruptAndOversized(t *testing.T) {
	invalid := fixture(t, "fake.png", "not an image", 0600)
	if _, err := AttachImages(invalid); err == nil {
		t.Fatal("accepted fake image")
	}
	valid := imageFixture(t, "png")
	data := []byte(content(t, valid))
	corrupt := fixture(t, "corrupt", string(data[:len(data)-15]), 0600)
	if _, err := AttachImages(corrupt); err == nil {
		t.Fatal("accepted truncated image with valid header")
	}
	if got, err := AttachImages(valid, invalid); err == nil || got != nil {
		t.Fatal("invalid batch returned partial attachments")
	}
	oversized := fixture(t, "large", strings.Repeat("x", MaxImageBytes+1), 0600)
	if _, err := AttachImages(oversized); err == nil {
		t.Fatal("accepted oversized file")
	}
	padded := fixture(t, "padded", string(data)+strings.Repeat("\x00", 4<<20), 0600)
	if _, err := AttachImages(padded, padded, padded); err == nil {
		t.Fatal("accepted oversized batch")
	}
	if _, err := AttachImages(); err == nil {
		t.Fatal("accepted no paths")
	}
	// A valid PNG header advertising huge dimensions must fail before decoding.
	huge := bytes.Clone(data)
	binary.BigEndian.PutUint32(huge[16:20], MaxImagePixels+1)
	binary.BigEndian.PutUint32(huge[20:24], 1)
	binary.BigEndian.PutUint32(huge[29:33], crc32.ChecksumIEEE(huge[12:29]))
	hugePath := fixture(t, "huge-dimensions", string(huge), 0600)
	if _, err := AttachImages(hugePath); err == nil || !strings.Contains(err.Error(), "pixel limit") {
		t.Fatalf("dimension guard did not run: %v", err)
	}
}

func TestSearchIssueBudgetIsExplicit(t *testing.T) {
	dir := t.TempDir()
	for n := 0; n < MaxSearchIssues+1; n++ {
		path := filepath.Join(dir, fmt.Sprintf("%03d", n))
		if err := os.WriteFile(path, []byte{0}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Search(dir, "needle", SearchOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Issues) != MaxSearchIssues || !got.ScanTruncated || !got.Truncated {
		t.Fatalf("unbounded issues %+v", got)
	}
}
func TestGIFCanvasMayExceedFirstFrame(t *testing.T) {
	var buf bytes.Buffer
	frame := image.NewPaletted(image.Rect(1, 1, 2, 2), color.Palette{color.Black, color.White})
	err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame}, Delay: []int{0}, Config: image.Config{ColorModel: frame.Palette, Width: 3, Height: 3}})
	if err != nil {
		t.Fatal(err)
	}
	path := fixture(t, "canvas.gif", buf.String(), 0600)
	got, err := AttachImages(path)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Width != 3 || got[0].Height != 3 {
		t.Fatalf("wrong logical canvas %+v", got)
	}
}

func TestValidateImageBytesAndMIME(t *testing.T) {
	path := imageFixture(t, "png")
	data := []byte(content(t, path))
	got, err := ValidateImage(data, "image/png")
	if err != nil || got.MIME != "image/png" || got.Path != "" || !bytes.Equal(got.Data, data) {
		t.Fatalf("valid byte image %+v %v", got, err)
	}
	for _, claimed := range []string{"image/jpeg", "text/plain", "image/png; charset=utf-8"} {
		if _, err := ValidateImage(data, claimed); err == nil {
			t.Fatalf("accepted MIME mismatch %s", claimed)
		}
	}
	if _, err := ValidateImage([]byte("not an image"), "image/png"); err == nil {
		t.Fatal("accepted invalid remote bytes")
	}
	if _, err := ValidateImage(make([]byte, MaxImageBytes+1), "image/png"); err == nil {
		t.Fatal("accepted oversized remote bytes")
	}
}

func TestRecursiveListAndSearchDoNotFollowSymlinkLoops(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	nested := filepath.Join(root, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "real.txt"), []byte("needle local\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "external.txt"), []byte("needle external\n"), 0600); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{"root-loop": root, "self-loop": "self-loop", "external-dir": outside, "external-file": filepath.Join(outside, "external.txt")}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(nested, name)); err != nil {
			t.Fatal(err)
		}
	}
	// Verify os.DirEntry.Info itself reports the link rather than its target.
	entries, err := os.ReadDir(nested)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if _, ok := links[entry.Name()]; ok {
			info, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode()&os.ModeSymlink == 0 || info.IsDir() {
				t.Fatalf("DirEntry.Info followed %s: %v", entry.Name(), info.Mode())
			}
		}
	}
	listed, err := List(root, ListOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if listed.Truncated || listed.ScanTruncated || len(listed.Entries) != 6 {
		t.Fatalf("unexpected recursive traversal %+v", listed)
	}
	linkCount := 0
	for _, entry := range listed.Entries {
		if entry.Kind == "symlink" {
			linkCount++
		}
		if strings.Contains(entry.Path, "external.txt") {
			t.Fatalf("escaped root through symlink: %+v", entry)
		}
	}
	if linkCount != len(links) {
		t.Fatalf("lost symlink metadata: %+v", listed)
	}
	searched, err := Search(root, "needle", SearchOptions{Recursive: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(searched.Matches) != 1 || searched.Matches[0].Path != filepath.Join(nested, "real.txt") || searched.Truncated || searched.ScanTruncated || len(searched.Issues) != 0 {
		t.Fatalf("search followed symlink %+v", searched)
	}
	if _, err := List(filepath.Join(nested, "external-dir"), ListOptions{Recursive: true}); err == nil {
		t.Fatal("accepted symlink root")
	}
}
