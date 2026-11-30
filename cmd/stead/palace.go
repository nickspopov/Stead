package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"html"
	"html/template"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/nickspopov/stead/internal/memory"
)

// palaceCommand renders committed memory into one private, self-contained HTML
// file for the owner. It only reads Git objects: no lock, service or writes to
// the memory repository, so it is safe while the runtime is running.
func palaceCommand(args []string) error {
	return palaceCommandIO(context.Background(), args, os.Stdout, os.Stderr)
}

func palaceCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer) error {
	usage := func() {
		fmt.Fprintln(diagnostic, "Usage: stead palace [--home PATH] [--out FILE] [--open]\nRead-only HTML view of committed memory. Default output: <home>/memory-palace.html (mode 0600).")
	}
	flags := flag.NewFlagSet("palace", flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = usage
	home := flags.String("home", defaultHome(), "agent home")
	output := flags.String("out", "", "output HTML file (default <home>/memory-palace.html)")
	open := flags.Bool("open", false, "open the file in a browser (macOS open, Linux xdg-open)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*home) == "" {
		return errors.New("palace requires a non-empty --home, with no positional arguments")
	}
	root := filepath.Join(*home, "memory")
	// memory.Open would create a missing directory; this command never writes there.
	if info, err := os.Lstat(root); err != nil {
		return err
	} else if !info.IsDir() {
		return errors.New("memory must be a directory, not a symlink or file")
	}
	mem, err := memory.Open(root)
	if err != nil {
		return err
	}
	page, err := buildPalace(ctx, mem)
	if err != nil {
		return err
	}
	page.Generated = time.Now().Format("2006-01-02 15:04:05 MST")
	var rendered bytes.Buffer
	if err = palaceTemplate.Execute(&rendered, page); err != nil {
		return err
	}
	path := *output
	if path == "" {
		path = filepath.Join(*home, "memory-palace.html")
	}
	if err = checkPalaceOut(*home, path); err != nil {
		return err
	}
	if err = writePrivate(path, rendered.Bytes()); err != nil {
		return err
	}
	fmt.Fprintln(out, path)
	if !*open {
		return nil
	}
	opener := "open"
	if runtime.GOOS == "linux" {
		opener = "xdg-open"
		if _, err = exec.LookPath(opener); err != nil || os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			_, err = fmt.Fprintln(diagnostic, "No browser launcher or display; open the file printed above in a browser.")
			return err
		}
	}
	return exec.CommandContext(ctx, opener, path).Run()
}

// checkPalaceOut keeps --out from replacing agent state: the file must be
// .html and no ancestor of its resolved directory may be <home>/memory or
// <home>/auth. os.SameFile compares inodes, so case-insensitive (APFS) or
// symlinked spellings of those directories are caught too.
func checkPalaceOut(home, path string) error {
	if !strings.HasSuffix(strings.ToLower(path), ".html") {
		return errors.New("palace --out must end with .html")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return err
	}
	var protected []os.FileInfo
	for _, name := range []string{"memory", "auth"} {
		info, err := os.Stat(filepath.Join(home, name))
		if errors.Is(err, os.ErrNotExist) {
			continue // a missing directory cannot contain the existing output directory
		}
		if err != nil {
			return err
		}
		protected = append(protected, info)
	}
	for ancestor := dir; ; ancestor = filepath.Dir(ancestor) {
		info, err := os.Stat(ancestor)
		if err != nil {
			return err
		}
		for _, p := range protected {
			if os.SameFile(info, p) {
				return fmt.Errorf("palace --out must not be inside %s", filepath.Join(home, p.Name()))
			}
		}
		if ancestor == filepath.Dir(ancestor) {
			return nil
		}
	}
}

// writePrivate replaces path atomically with a 0600 file, whatever mode or
// symlink was there before: memory can contain personal facts.
func writePrivate(path string, data []byte) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".memory-palace-*.html")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

type palaceFile struct {
	ID, Path, Description, Date string
	Body                        template.HTML
}

type palaceDir struct {
	Path, Description, Date string
	Index                   *palaceFile
	Files                   []*palaceFile
	Dirs                    []*palaceDir
}

type palacePage struct {
	Revision, Generated string
	Root                *palaceDir
	Files               []*palaceFile // every file once, in tree order, for the content pane
}

// palaceReaders bounds concurrent read-only memory calls (each runs git).
const palaceReaders = 8

type palaceBuilder struct {
	ctx      context.Context
	mem      *memory.Memory
	revision string
	paths    []string
	slots    chan struct{}
}

// buildPalace pins one revision and opens every directory with ListAt.
func buildPalace(ctx context.Context, mem *memory.Memory) (*palacePage, error) {
	snapshot, err := mem.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	all, err := mem.PathsAt(ctx, snapshot.Revision)
	if err != nil {
		return nil, err
	}
	b := &palaceBuilder{ctx: ctx, mem: mem, revision: snapshot.Revision, paths: all, slots: make(chan struct{}, palaceReaders)}
	page := &palacePage{Revision: snapshot.Revision}
	if page.Root, err = b.dir(""); err != nil {
		return nil, err
	}
	page.number(page.Root)
	return page, nil
}

// number assigns content-pane IDs in tree order after the concurrent build.
func (p *palacePage) number(d *palaceDir) {
	files := d.Files
	if d.Index != nil {
		files = append([]*palaceFile{d.Index}, files...)
	}
	for _, f := range files {
		f.ID = fmt.Sprintf("f%d", len(p.Files))
		p.Files = append(p.Files, f)
	}
	for _, sub := range d.Dirs {
		p.number(sub)
	}
}

func (b *palaceBuilder) limited(call func() error) error {
	b.slots <- struct{}{}
	defer func() { <-b.slots }()
	return call()
}

// dir lists files before subdirectories, each group most recently edited
// first as ListAt orders them. Children beyond memory.MaxListEntries come from
// the path list without recency or description, so the view stays complete.
func (b *palaceBuilder) dir(dir string) (*palaceDir, error) {
	var listing memory.Listing
	err := b.limited(func() (err error) {
		listing, err = b.mem.ListAt(b.ctx, b.revision, dir)
		return err
	})
	if err != nil {
		return nil, err
	}
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	d := &palaceDir{Path: prefix}
	if listing.Index != "" {
		d.Index = &palaceFile{Path: prefix + "MEMORY.md", Body: renderMarkdown(listing.Index)}
	}
	entries := listing.Entries
	if listing.Total > len(entries) {
		shown := map[string]bool{}
		for _, e := range entries {
			shown[e.Path] = true
		}
		for _, p := range b.paths {
			rest, ok := strings.CutPrefix(p, prefix)
			if !ok || rest == "MEMORY.md" {
				continue
			}
			child := memory.ListEntry{Path: p}
			if name, _, nested := strings.Cut(rest, "/"); nested {
				child = memory.ListEntry{Path: prefix + name + "/", Directory: true}
			}
			if !shown[child.Path] {
				shown[child.Path] = true
				entries = append(entries, child)
			}
		}
	}
	var wait sync.WaitGroup
	errs := make([]error, len(entries))
	for i, e := range entries {
		if e.Directory {
			sub := &palaceDir{}
			d.Dirs = append(d.Dirs, sub)
			wait.Add(1)
			go func() {
				defer wait.Done()
				built, err := b.dir(strings.TrimSuffix(e.Path, "/"))
				if err == nil {
					*sub = *built
					sub.Description, sub.Date = e.Description, palaceDate(e.LastEdited)
				}
				errs[i] = err
			}()
			continue
		}
		f := &palaceFile{Path: e.Path, Description: e.Description, Date: palaceDate(e.LastEdited)}
		d.Files = append(d.Files, f)
		wait.Add(1)
		go func() {
			defer wait.Done()
			errs[i] = b.limited(func() error {
				content, err := b.mem.ReadAt(b.ctx, b.revision, e.Path)
				f.Body = renderMarkdown(content)
				return err
			})
		}()
	}
	wait.Wait()
	return d, errors.Join(errs...)
}

func palaceDate(seconds int64) string {
	if seconds == 0 {
		return ""
	}
	return time.Unix(seconds, 0).Format("2006-01-02")
}

var (
	mdHeading = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	mdList    = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+(.*)$`)
	mdLink    = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	mdBold    = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	mdItalic  = regexp.MustCompile(`\*([^*\s][^*]*)\*`)
)

// renderMarkdown is a deliberately small renderer: headings, paragraphs,
// lists, fenced code, inline code, bold, italics and links as plain text.
// Every piece of source text is HTML-escaped; only fixed tags are emitted.
func renderMarkdown(source string) template.HTML {
	lines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	var b strings.Builder
	if len(lines) > 1 && lines[0] == "---" {
		for i := 1; i < len(lines); i++ {
			if lines[i] == "---" {
				fmt.Fprintf(&b, "<pre class=\"meta\">%s</pre>\n", html.EscapeString(strings.Join(lines[1:i], "\n")))
				lines = lines[i+1:]
				break
			}
		}
	}
	var paragraph []string
	list, fence := "", false
	flush := func() {
		if len(paragraph) > 0 {
			fmt.Fprintf(&b, "<p>%s</p>\n", renderInline(strings.Join(paragraph, " ")))
			paragraph = nil
		}
	}
	closeList := func() {
		if list != "" {
			fmt.Fprintf(&b, "</%s>\n", list)
			list = ""
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if fence {
			if strings.HasPrefix(trimmed, "```") {
				b.WriteString("</code></pre>\n")
				fence = false
			} else {
				b.WriteString(html.EscapeString(line) + "\n")
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			flush()
			closeList()
			b.WriteString("<pre><code>")
			fence = true
			continue
		}
		if trimmed == "" {
			flush()
			closeList()
			continue
		}
		if trimmed == "---" || trimmed == "***" {
			flush()
			closeList()
			b.WriteString("<hr>\n")
			continue
		}
		if m := mdHeading.FindStringSubmatch(trimmed); m != nil {
			flush()
			closeList()
			fmt.Fprintf(&b, "<h%d>%s</h%d>\n", len(m[1]), renderInline(m[2]), len(m[1]))
			continue
		}
		if m := mdList.FindStringSubmatch(line); m != nil {
			flush()
			tag := "ul"
			if m[2][0] >= '0' && m[2][0] <= '9' {
				tag = "ol"
			}
			if list != tag {
				closeList()
				fmt.Fprintf(&b, "<%s>\n", tag)
				list = tag
			}
			fmt.Fprintf(&b, "<li style=\"margin-left:%dem\">%s</li>\n", len(m[1])/2, renderInline(m[3]))
			continue
		}
		closeList()
		paragraph = append(paragraph, trimmed)
	}
	flush()
	closeList()
	if fence {
		b.WriteString("</code></pre>\n")
	}
	return template.HTML(b.String())
}

func renderInline(text string) string {
	parts := strings.Split(text, "`")
	if len(parts)%2 == 0 { // an unmatched backtick stays literal
		parts[len(parts)-2] += "`" + parts[len(parts)-1]
		parts = parts[:len(parts)-1]
	}
	var b strings.Builder
	for i, part := range parts {
		if i%2 == 1 {
			b.WriteString("<code>" + html.EscapeString(part) + "</code>")
			continue
		}
		escaped := html.EscapeString(mdLink.ReplaceAllString(part, "$1 ($2)"))
		escaped = mdBold.ReplaceAllString(escaped, "<strong>$1</strong>")
		b.WriteString(mdItalic.ReplaceAllString(escaped, "<em>$1</em>"))
	}
	return b.String()
}

func palaceSearch(path, description string) string {
	return strings.ToLower(path + " " + description)
}

func palaceName(path string) string {
	path = strings.TrimSuffix(path, "/")
	return path[strings.LastIndex(path, "/")+1:]
}

var palaceTemplate = template.Must(template.New("palace").Funcs(template.FuncMap{"search": palaceSearch, "name": palaceName}).Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Stead Memory Palace</title>
<style>
body{margin:0;font:15px/1.5 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;color:#1d1d1f;background:#fafafa;display:flex;flex-direction:column;height:100vh}
header{padding:10px 16px;border-bottom:1px solid #ddd;background:#fff;display:flex;gap:16px;align-items:baseline;flex-wrap:wrap}
header h1{font-size:18px;margin:0}
header .meta{color:#666;font-size:13px}
header code{font-size:12px}
main{flex:1;display:flex;min-height:0}
nav{width:380px;overflow:auto;border-right:1px solid #ddd;background:#fff;padding:8px}
nav input{width:100%;box-sizing:border-box;padding:6px 8px;margin-bottom:8px;font:inherit}
nav h2{font-size:12px;text-transform:uppercase;color:#888;margin:10px 4px 4px}
nav details{margin-left:4px}
nav details details{margin-left:14px}
nav summary{cursor:pointer;padding:3px 4px}
nav summary .path{font-weight:600}
.item{display:block;width:100%;text-align:left;border:0;background:none;padding:3px 6px;margin-left:14px;font:inherit;cursor:pointer;border-radius:4px}
.item:hover{background:#f0f0f5}
.item.active{background:#e3e8ff}
.desc{display:block;color:#666;font-size:12px}
.date{color:#999;font-size:12px;margin-left:6px}
section{flex:1;overflow:auto;padding:16px 28px}
article h1,article h2,article h3{line-height:1.25}
article .path{color:#888;font-size:13px}
pre{background:#f3f3f3;padding:8px;overflow:auto;white-space:pre-wrap}
code{background:#f3f3f3;padding:0 3px}
pre code{padding:0}
pre.meta{color:#666;font-size:13px}
</style>
</head>
<body>
<header><h1>Memory Palace</h1>
<span class="meta">Memory revision: <code>{{.Revision}}</code></span>
<span class="meta">Generated: {{.Generated}}</span>
<span class="meta">Read-only, committed memory (refs/heads/main)</span></header>
<main>
<nav>
<input id="search" type="search" placeholder="Search paths and descriptions" autocomplete="off">
<h2>Root files</h2>
{{with .Root}}{{with .Index}}{{template "item" .}}{{end}}{{range .Files}}{{template "item" .}}{{end}}
<h2>Directories</h2>
{{range .Dirs}}{{template "dir" .}}{{else}}<p class="desc">No subdirectories</p>{{end}}{{end}}
</nav>
<section>
{{range .Files}}<article id="{{.ID}}" hidden>
<div class="path">{{.Path}}{{if .Date}} · edited {{.Date}}{{end}}</div>
{{.Body}}
</article>
{{end}}
</section>
</main>
<script>
(function () {
  var items = Array.prototype.slice.call(document.querySelectorAll(".item"));
  var dirs = Array.prototype.slice.call(document.querySelectorAll("nav details")).reverse();
  function show(item) {
    items.forEach(function (i) { i.classList.remove("active"); });
    document.querySelectorAll("article").forEach(function (a) { a.hidden = true; });
    item.classList.add("active");
    document.getElementById(item.dataset.target).hidden = false;
  }
  items.forEach(function (i) { i.addEventListener("click", function () { show(i); }); });
  if (items.length) { show(items[0]); }
  document.getElementById("search").addEventListener("input", function (event) {
    var query = event.target.value.trim().toLowerCase();
    items.forEach(function (i) { i.hidden = query !== "" && i.dataset.search.indexOf(query) < 0; });
    dirs.forEach(function (d) {
      if (query !== "" && d.dataset.search.indexOf(query) >= 0) {
        d.querySelectorAll(".item, details").forEach(function (e) { e.hidden = false; });
        d.hidden = false;
      } else {
        d.hidden = query !== "" && !d.querySelector(".item:not([hidden]), details:not([hidden])");
      }
      if (query !== "") { d.open = true; }
    });
  });
})();
</script>
</body>
</html>
{{define "item"}}<button class="item" data-target="{{.ID}}" data-search="{{search .Path .Description}}" title="{{.Path}}">{{name .Path}}{{if .Date}}<span class="date">{{.Date}}</span>{{end}}{{if .Description}}<span class="desc">{{.Description}}</span>{{end}}</button>
{{end}}{{define "dir"}}<details open data-search="{{search .Path .Description}}"><summary title="{{.Path}}"><span class="path">{{name .Path}}/</span>{{if .Date}}<span class="date">{{.Date}}</span>{{end}}{{if .Description}}<span class="desc">{{.Description}}</span>{{end}}</summary>
{{with .Index}}{{template "item" .}}{{end}}{{range .Files}}{{template "item" .}}{{end}}{{range .Dirs}}{{template "dir" .}}{{end}}</details>
{{end}}`))
