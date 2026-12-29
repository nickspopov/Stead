// Package hostfiles provides bounded trusted-host file tools. It is not a sandbox.
package hostfiles

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	MaxTextBytes         = 8 << 20
	MaxReadBytes         = 1 << 20
	MaxScanBytes         = 32 << 20
	MaxScanEntries       = 10000
	MaxDepth             = 16
	DefaultLimit         = 100
	MaxLimit             = 1000
	MaxMatchBytes        = 2048
	MaxSearchIssues      = 100
	MaxSearchOutputBytes = 1 << 20
)

var ErrBinary = errors.New("file is binary or not valid UTF-8")

type ReadOptions struct {
	Offset int `json:"offset"`
	Limit  int `json:"limit"`
}
type ReadResult struct {
	Path       string `json:"path"`
	Content    string `json:"content"`
	Offset     int    `json:"offset"`
	NextOffset int    `json:"next_offset"`
	TotalLines int    `json:"total_lines"`
	Truncated  bool   `json:"truncated"`
}
type EditResult struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	Bytes        int    `json:"bytes"`
}
type WriteResult struct {
	Path  string `json:"path"`
	Bytes int    `json:"bytes"`
}
type ListOptions struct {
	Offset    int  `json:"offset"`
	Limit     int  `json:"limit"`
	Recursive bool `json:"recursive"`
}
type Entry struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	Size int64  `json:"size"`
	Mode string `json:"mode"`
}
type ListResult struct {
	Path          string  `json:"path"`
	Entries       []Entry `json:"entries"`
	NextOffset    int     `json:"next_offset"`
	Truncated     bool    `json:"truncated"`
	ScanTruncated bool    `json:"scan_truncated"`
}
type SearchOptions struct {
	Offset     int  `json:"offset"`
	Limit      int  `json:"limit"`
	Recursive  bool `json:"recursive"`
	Regex      bool `json:"regex"`
	IgnoreCase bool `json:"ignore_case"`
}
type Match struct {
	Path      string `json:"path"`
	Line      int    `json:"line"`
	Column    int    `json:"column"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}
type Issue struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}
type SearchResult struct {
	Matches       []Match `json:"matches"`
	Issues        []Issue `json:"issues"`
	NextOffset    int     `json:"next_offset"`
	Truncated     bool    `json:"truncated"`
	ScanTruncated bool    `json:"scan_truncated"`
}

func page(offset, limit int) (int, error) {
	if offset < 0 {
		return 0, errors.New("offset must be nonnegative")
	}
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaxLimit {
		return 0, fmt.Errorf("limit must be between 1 and %d", MaxLimit)
	}
	return limit, nil
}
func regular(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected regular file (symlink targets are not followed)", path)
	}
	return info, nil
}
func readBytes(path string, max int64) ([]byte, os.FileInfo, error) {
	info, err := regular(path)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > max {
		return nil, nil, fmt.Errorf("%s: file exceeds %d-byte limit", path, max)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(info, opened) {
		return nil, nil, fmt.Errorf("%s: file changed while opening", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > max {
		return nil, nil, fmt.Errorf("%s: file exceeds %d-byte limit", path, max)
	}
	return data, info, nil
}
func textBytes(data []byte) error {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return ErrBinary
	}
	return nil
}
func readText(path string) ([]byte, os.FileInfo, error) {
	data, info, err := readBytes(path, MaxTextBytes)
	if err == nil {
		err = textBytes(data)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	return data, info, nil
}
func lines(text string) []string {
	if text == "" {
		return nil
	}
	ls := strings.SplitAfter(text, "\n")
	if ls[len(ls)-1] == "" {
		ls = ls[:len(ls)-1]
	}
	return ls
}
func Read(path string, opts ReadOptions) (ReadResult, error) {
	limit, err := page(opts.Offset, opts.Limit)
	if err != nil {
		return ReadResult{}, err
	}
	data, _, err := readText(path)
	if err != nil {
		return ReadResult{}, err
	}
	ls := lines(string(data))
	start := min(opts.Offset, len(ls))
	end := start
	size := 0
	for end < len(ls) && end-start < limit {
		if size+len(ls[end]) > MaxReadBytes {
			break
		}
		size += len(ls[end])
		end++
	}
	if end == start && end < len(ls) {
		return ReadResult{}, fmt.Errorf("line %d exceeds %d-byte output limit", end+1, MaxReadBytes)
	}
	return ReadResult{Path: path, Content: strings.Join(ls[start:end], ""), Offset: start, NextOffset: end, TotalLines: len(ls), Truncated: end < len(ls)}, nil
}

// replace stages bytes in the target directory, then commits in one filesystem
// operation. For new files, link is an atomic create-if-absent, never an overwrite.
func replace(path string, data []byte, mode os.FileMode, existing os.FileInfo) error {
	dir, _ := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, ".stead-file-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	defer tmp.Close()
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Chmod(mode); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if existing == nil {
		return os.Link(name, path)
	}
	current, err := regular(path)
	if err != nil {
		return err
	}
	if !os.SameFile(existing, current) || existing.Size() != current.Size() || !existing.ModTime().Equal(current.ModTime()) {
		return fmt.Errorf("%s: file changed before replacement", path)
	}
	return os.Rename(name, path)
}
func Edit(path, oldStr, newStr string) (EditResult, error) {
	if oldStr == "" {
		return EditResult{}, errors.New("old_str must not be empty")
	}
	if err := textBytes([]byte(oldStr + newStr)); err != nil {
		return EditResult{}, err
	}
	data, info, err := readText(path)
	if err != nil {
		return EditResult{}, err
	}
	count := strings.Count(string(data), oldStr)
	if count != 1 {
		return EditResult{}, fmt.Errorf("old_str must match exactly once; found %d matches", count)
	}
	updated := []byte(strings.Replace(string(data), oldStr, newStr, 1))
	if len(updated) > MaxTextBytes {
		return EditResult{}, fmt.Errorf("result exceeds %d-byte limit", MaxTextBytes)
	}
	if err := replace(path, updated, info.Mode(), info); err != nil {
		return EditResult{}, err
	}
	return EditResult{Path: path, Replacements: 1, Bytes: len(updated)}, nil
}
func Write(path, content string, overwrite bool) (WriteResult, error) {
	data := []byte(content)
	if len(data) > MaxTextBytes {
		return WriteResult{}, fmt.Errorf("content exceeds %d-byte limit", MaxTextBytes)
	}
	if err := textBytes(data); err != nil {
		return WriteResult{}, err
	}
	info, err := os.Lstat(path)
	mode := os.FileMode(0600)
	if err == nil {
		if !info.Mode().IsRegular() {
			return WriteResult{}, fmt.Errorf("%s: expected regular file (symlink targets are not followed)", path)
		}
		if !overwrite {
			return WriteResult{}, fmt.Errorf("%s: file exists; overwrite must be true", path)
		}
		mode = info.Mode()
	} else if errors.Is(err, os.ErrNotExist) {
		info = nil
	} else {
		return WriteResult{}, err
	}
	if err := replace(path, data, mode, info); err != nil {
		return WriteResult{}, err
	}
	return WriteResult{Path: path, Bytes: len(data)}, nil
}

// directoryEntries bounds allocations before sorting. Oversized individual
// directories fail rather than exposing an unstable filesystem-order prefix.
func directoryEntries(path string, remaining int) ([]os.DirEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(remaining + 1)
	if err != nil && err != io.EOF {
		return nil, err
	}
	if len(entries) > remaining {
		return nil, fmt.Errorf("%s: directory exceeds remaining %d-entry scan budget", path, remaining)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}
func scan(path string, recursive bool) ([]Entry, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, false, err
	}
	if !info.IsDir() {
		return nil, false, fmt.Errorf("%s: expected directory (symlink targets are not followed)", path)
	}
	result := make([]Entry, 0)
	truncated := false
	var walk func(string, int) error
	walk = func(dir string, depth int) error {
		entries, err := directoryEntries(dir, MaxScanEntries-len(result))
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if len(result) == MaxScanEntries {
				truncated = true
				return nil
			}
			// Join cleans link/.. lexically, which may name a different directory.
			p := strings.TrimSuffix(dir, string(os.PathSeparator)) + string(os.PathSeparator) + entry.Name()
			inf, err := entry.Info()
			if err != nil {
				return err
			}
			kind := "other"
			switch {
			case inf.Mode().IsRegular():
				kind = "file"
			case inf.IsDir():
				kind = "directory"
			case inf.Mode()&os.ModeSymlink != 0:
				kind = "symlink"
			}
			result = append(result, Entry{Path: p, Name: entry.Name(), Kind: kind, Size: inf.Size(), Mode: inf.Mode().String()})
			if recursive && inf.IsDir() {
				if depth == MaxDepth || len(result) == MaxScanEntries {
					truncated = true
				} else if err := walk(p, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(path, 0); err != nil {
		return nil, false, err
	}
	return result, truncated, nil
}
func List(path string, opts ListOptions) (ListResult, error) {
	limit, err := page(opts.Offset, opts.Limit)
	if err != nil {
		return ListResult{}, err
	}
	entries, cut, err := scan(path, opts.Recursive)
	if err != nil {
		return ListResult{}, err
	}
	start := min(opts.Offset, len(entries))
	end := start + min(limit, len(entries)-start)
	return ListResult{Path: path, Entries: entries[start:end], NextOffset: end, Truncated: end < len(entries) || cut, ScanTruncated: cut}, nil
}
func Search(path, query string, opts SearchOptions) (SearchResult, error) {
	limit, err := page(opts.Offset, opts.Limit)
	if err != nil {
		return SearchResult{}, err
	}
	if query == "" {
		return SearchResult{}, errors.New("query must not be empty")
	}
	pattern := query
	if !opts.Regex {
		pattern = regexp.QuoteMeta(pattern)
	}
	if opts.IgnoreCase {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return SearchResult{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return SearchResult{}, err
	}
	paths := []string{path}
	cut := false
	if info.IsDir() {
		entries, c, err := scan(path, opts.Recursive)
		if err != nil {
			return SearchResult{}, err
		}
		cut = c
		paths = nil
		for _, e := range entries {
			if e.Kind == "file" {
				paths = append(paths, e.Path)
			}
		}
	}
	out := SearchResult{Matches: []Match{}, Issues: []Issue{}, NextOffset: opts.Offset, ScanTruncated: cut}
	seen := 0
	scannedBytes := 0
	outputBytes := 0
	for _, p := range paths {
		stat, err := regular(p)
		if err == nil && stat.Size() > int64(MaxScanBytes-scannedBytes) {
			out.ScanTruncated = true
			break
		}
		data, _, err := readBytes(p, MaxTextBytes)
		scannedBytes += len(data)
		if err == nil {
			if textErr := textBytes(data); textErr != nil {
				err = fmt.Errorf("%s: %w", p, textErr)
			}
		}
		if err != nil {
			if !info.IsDir() {
				return SearchResult{}, err
			}
			if len(out.Issues) == MaxSearchIssues {
				out.ScanTruncated = true
				break
			}
			out.Issues = append(out.Issues, Issue{Path: p, Error: err.Error()})
			continue
		}
		for n, line := range lines(string(data)) {
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			loc := re.FindStringIndex(line)
			if loc == nil {
				continue
			}
			seen++
			if seen <= opts.Offset {
				continue
			}
			if len(out.Matches) == limit {
				out.Truncated = true
				return out, nil
			}
			text := line
			short := false
			if len(text) > MaxMatchBytes {
				start := max(0, loc[0]-MaxMatchBytes/4)
				for start > 0 && !utf8.RuneStart(text[start]) {
					start--
				}
				end := min(len(text), start+MaxMatchBytes)
				for end < len(text) && !utf8.RuneStart(text[end]) {
					end--
				}
				text = text[start:end]
				short = true
			}
			if outputBytes+len(text) > MaxSearchOutputBytes {
				out.Truncated = true
				return out, nil
			}
			outputBytes += len(text)
			out.Matches = append(out.Matches, Match{Path: p, Line: n + 1, Column: loc[0] + 1, Text: text, Truncated: short})
			out.NextOffset++
		}
	}
	out.Truncated = out.ScanTruncated
	return out, nil
}
