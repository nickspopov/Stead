package memory

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// The catalog is the snapshot's listing of nested files: one line per
// directory in path order, followed by the directory's own files. When it
// exceeds its budget, the directory whose file lines cost most folds to one
// line with its file count, then the next, until the listing fits.
const (
	// maxCatalogBytes is 10,000 tokens at three bytes per token, the Resident
	// estimate; the ordinary hard input limit counts every byte as a token.
	// The catalog does not count toward MaxCoreChars.
	maxCatalogBytes            = 3 * 10_000
	maxCatalogDescriptionChars = 120
	maxDescribedBytes          = utf8.UTFMax * MaxFileChars // a larger file cannot be valid
	catalogHeader              = "\n## Deferred memory\nA file's path is its directory line's path plus its name; a directory's description comes from its MEMORY.md. Open files with memory.read. \"(N files)\" are not named here: browse them with memory.list or memory.search.\n"
)

type catalogDir struct {
	path   string // ends with "/"
	index  *entry // its MEMORY.md
	files  []*entry
	folded bool
}

// describer returns a file's cached description, "" when it has none.
type describer func(*entry) string

func undescribed(*entry) string { return "" }

func (d *catalogDir) line(describe describer) string {
	line := "- " + d.path
	if d.folded && len(d.files) == 1 {
		line += " (1 file)"
	} else if d.folded {
		line += fmt.Sprintf(" (%d files)", len(d.files))
	}
	if d.index != nil {
		if description := describe(d.index); description != "" {
			line += " — " + description
		}
	}
	return line + "\n"
}

func (d *catalogDir) fileLine(file *entry, describe describer) string {
	line := "  - " + strings.TrimPrefix(file.path, d.path)
	if description := describe(file); description != "" {
		line += " — " + description
	}
	return line + "\n"
}

// catalogDirs returns every directory that holds nested, at any depth.
func catalogDirs(nested []entry) []*catalogDir {
	var dirs []*catalogDir
	byPath := map[string]*catalogDir{}
	for i := range nested {
		file := &nested[i]
		var dir *catalogDir
		for at := range len(file.path) {
			if file.path[at] != '/' {
				continue
			}
			path := file.path[:at+1]
			if dir = byPath[path]; dir == nil {
				dir = &catalogDir{path: path}
				byPath[path] = dir
				dirs = append(dirs, dir)
			}
		}
		if file.isIndex() {
			dir.index = file
		} else {
			dir.files = append(dir.files, file)
		}
	}
	slices.SortFunc(dirs, func(a, b *catalogDir) int { return cmp.Compare(a.path, b.path) })
	return dirs
}

// foldCatalog folds directories until the listing fits or none is left to
// fold. Directories of equal cost fold in path order.
func foldCatalog(dirs []*catalogDir, describe describer) {
	size := len(catalogHeader)
	costs := make(map[*catalogDir]int, len(dirs))
	for _, dir := range dirs {
		size += len(dir.line(describe))
		if dir.folded {
			continue
		}
		for _, file := range dir.files {
			costs[dir] += len(dir.fileLine(file, describe))
		}
		size += costs[dir]
	}
	order := slices.Clone(dirs)
	slices.SortStableFunc(order, func(a, b *catalogDir) int { return cmp.Compare(costs[b], costs[a]) })
	for _, dir := range order {
		if size <= maxCatalogBytes || costs[dir] == 0 {
			return
		}
		size -= costs[dir] + len(dir.line(describe))
		dir.folded = true
		size += len(dir.line(describe))
	}
}

// catalogReads folds dirs by paths alone, before any file is read, and returns the files whose
// descriptions the listing can still show. Descriptions only lengthen lines,
// so the budget bounds the reads however many files memory holds.
func catalogReads(dirs []*catalogDir) []*entry {
	foldCatalog(dirs, undescribed)
	var reads []*entry
	size := len(catalogHeader)
	for _, dir := range dirs {
		if size += len(dir.line(undescribed)); size > maxCatalogBytes {
			break
		}
		if dir.index != nil {
			reads = append(reads, dir.index)
		}
		if dir.folded {
			continue
		}
		for _, file := range dir.files {
			size += len(dir.fileLine(file, undescribed))
			reads = append(reads, file)
		}
	}
	return reads
}

// renderCatalog renders the dirs that catalogReads prepared.
func renderCatalog(dirs []*catalogDir, describe describer) string {
	foldCatalog(dirs, describe)
	var text strings.Builder
	text.WriteString(catalogHeader)
	cut, cutAt := 0, 0 // the last directory boundary that leaves room for the closing line
	for i, dir := range dirs {
		if text.Len() <= maxCatalogBytes-100 {
			cut, cutAt = i, text.Len()
		}
		text.WriteString(dir.line(describe))
		if !dir.folded {
			for _, file := range dir.files {
				text.WriteString(dir.fileLine(file, describe))
			}
		}
		if text.Len() > maxCatalogBytes {
			return text.String()[:cutAt] + fmt.Sprintf("- … %d more directories; open them with memory.list\n", len(dirs)-cut)
		}
	}
	return text.String()
}

// describeCatalogFile returns the description of a nested file. An invalid
// file has none; it never fails the snapshot.
func describeCatalogFile(file entry, content string) string {
	if validContent(file.path, content) != nil {
		return ""
	}
	describe := describeContent
	if file.isIndex() {
		describe = describeIndex
	}
	return strings.Clone(clipRunes(describe(content), maxCatalogDescriptionChars))
}
