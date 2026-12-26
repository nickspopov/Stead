package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	imagepkg "image"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
	_ "modernc.org/sqlite"
)

var updateGolden = flag.Bool("update", false, "update golden files")

// goldenNormalizer performs every normalisation applied to golden recordings.
// Nothing is dropped silently; every transformation is listed here:
//  1. Temporary & host paths: tempDir (raw and symlink-resolved), pythonBin, repoRoot -> <TMPDIR>, <PYTHON>, <REPO>;
//     Host OS/arch line "Host: <os>/<arch>" -> "Host: <HOST>".
//  2. Wall-clock dates/times:
//     - "Local date at run start: ...; time zone: ...." -> "Local date at run start: <DATE>; time zone: <TZ>."
//     - Host timestamps "Mon 2006-01-02 15:04 TZ (UTC+HH:MM)" -> <HOST_TIME>
//     - RFC3339 timestamps -> <RFC3339>
//     - JSON nanosecond timestamp fields (created_ns, started_ns, finished_ns, on_since_ns, updated_ns,
//     at_ns, last_activity_ns, updatedAt, savedAt, createdAt, startedAt, pausedAt, etc.) -> <TS_NS> / <RFC3339>
//     - Non-zero DB timestamp columns (created_ns, started_ns, finished_ns, on_since_ns) -> <TS_NS>
//     - Non-zero Event.At -> <TIME>
//  3. Durations: non-zero Event.DurationNS -> <DURATION>; omitempty JSON "durationMs" stripped so 0ms and >=1ms runs match.
//  4. Random IDs (stable numbering by first appearance):
//     - UUIDs and hex IDs (conversation IDs, run IDs, action IDs, goal IDs, task IDs, git SHAs) -> <ID_N> or <SHA_N>.
//     - Explicitly registered random IDs (e.g. from DB rows) -> stable <CONV_N>, <RUN_N>, <ACTION_N>, <GOAL_N>, <SHA_N>.
//     - System-prompt-derived hashes ("prefix":"<64-hex>", "blocks":"<b64>") -> stable <PREFIX_N>, <BLOCKS_N> (preserves equality/inequality across steps while staying portable across temp paths, dates, and OS/arch).
//  5. Ports and PIDs: 127.0.0.1:<port> -> 127.0.0.1:<PORT>; pid=<num> / "pid":<num> -> <PID>.
type goldenNormalizer struct {
	mu       sync.Mutex
	paths    [][2]string
	ids      map[string]string
	counts   map[string]int
	prefixes []string
}

var (
	reLocalDate        = regexp.MustCompile(`Local date at run start: [^;]+; time zone: [^.]+\.`)
	reHostOSArch       = regexp.MustCompile(`Host: [a-z0-9_]+/[a-z0-9_]+`)
	reHostTime         = regexp.MustCompile(`\b(?:Mon|Tue|Wed|Thu|Fri|Sat|Sun) \d{4}-\d{2}-\d{2} \d{2}:\d{2} [A-Z0-9+-]+ \(UTC[+-]\d{2}:\d{2}\)`)
	reRFC3339          = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})\b`)
	reJSONTsNS         = regexp.MustCompile(`("(?:[a-zA-Z0-9_]*(?:_ns|NS|Ns|At))":\s*)1\d{17,19}`)
	reJSONDurMs        = regexp.MustCompile(`,"durationMs":\s*\d+`)
	reGoalViewHash     = regexp.MustCompile(`(continual/v1/goal-view/)([0-9a-f]{64})`)
	reUUID             = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reHexID32          = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	reHexSHA40         = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	rePort             = regexp.MustCompile(`127\.0\.0\.1:\d+`)
	rePIDEq            = regexp.MustCompile(`\bpid=\d+\b`)
	rePIDJSON          = regexp.MustCompile(`("pid":\s*)\d+`)
	reShortSHA         = regexp.MustCompile(`(commit |revision |base |head |from |to |pinned at |memory |\()([0-9a-f]{12})(\b|\))`)
	reSkillFingerprint = regexp.MustCompile(`(\\?"fingerprint\\?":\\?")[0-9a-f]{64}(\\?")`)
	rePrefixHash       = regexp.MustCompile(`("prefix":")([0-9a-f]{64})(")`)
	reSystemBlocks     = regexp.MustCompile(`("blocks":")([A-Za-z0-9+/=]{32,})(")`)
	reLastEdited       = regexp.MustCompile(`([\x27"]LastEdited[\x27"]:\s*)\d{10}`)
)

func newGoldenNormalizer(tempDir, pythonBin, repoRoot string) *goldenNormalizer {
	n := &goldenNormalizer{
		ids:    map[string]string{},
		counts: map[string]int{},
	}
	addPath := func(raw, repl string) {
		if raw == "" {
			return
		}
		if resolved, err := filepath.EvalSymlinks(raw); err == nil && resolved != raw {
			n.paths = append(n.paths, [2]string{resolved, repl})
		}
		n.paths = append(n.paths, [2]string{raw, repl})
	}
	addPath(tempDir, "<TMPDIR>")
	addPath(pythonBin, "<PYTHON>")
	addPath(repoRoot, "<REPO>")
	sort.Slice(n.paths, func(i, j int) bool { return len(n.paths[i][0]) > len(n.paths[j][0]) })
	return n
}

func (n *goldenNormalizer) addPathAlias(raw, repl string) {
	if raw == "" {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if resolved, err := filepath.EvalSymlinks(raw); err == nil && resolved != raw {
		n.paths = append(n.paths, [2]string{resolved, repl})
	}
	n.paths = append(n.paths, [2]string{raw, repl})
	sort.Slice(n.paths, func(i, j int) bool { return len(n.paths[i][0]) > len(n.paths[j][0]) })
}

func fixedLenDummy(base, leaf string, targetLen int) string {
	// Pad a subdirectory name inside base so the full path is always targetLen bytes,
	// making byte-based token estimates independent of OS temp dir and checkout path length.
	prefix := base + string(filepath.Separator)
	suffix := string(filepath.Separator) + leaf
	pad := targetLen - len(prefix) - len(suffix)
	if pad < 1 {
		return filepath.Join(base, leaf)
	}
	return prefix + strings.Repeat("p", pad) + suffix
}

func fixedLenDir(t *testing.T, base, leaf string, targetLen int) string {
	t.Helper()
	p := fixedLenDummy(base, leaf, targetLen)
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func fixedLenSymlink(t *testing.T, base, leaf, target string, targetLen int) string {
	t.Helper()
	p := fixedLenDummy(base, leaf, targetLen)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (n *goldenNormalizer) register(kind, val string) string {
	if val == "" {
		return ""
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if repl, ok := n.ids[val]; ok {
		return repl
	}
	n.counts[kind]++
	repl := fmt.Sprintf("<%s_%d>", kind, n.counts[kind])
	n.ids[val] = repl
	n.prefixes = append(n.prefixes, val)
	sort.Slice(n.prefixes, func(i, j int) bool { return len(n.prefixes[i]) > len(n.prefixes[j]) })
	// Also register 12-char short prefix for 40-char git SHAs.
	if kind == "SHA" && len(val) == 40 {
		shortVal := val[:12]
		if _, exists := n.ids[shortVal]; !exists {
			n.ids[shortVal] = fmt.Sprintf("<SHA_%d_SHORT>", n.counts[kind])
			n.prefixes = append(n.prefixes, shortVal)
			sort.Slice(n.prefixes, func(i, j int) bool { return len(n.prefixes[i]) > len(n.prefixes[j]) })
		}
	}
	return repl
}

func (n *goldenNormalizer) norm(s string) string {
	if s == "" {
		return s
	}
	n.mu.Lock()
	for _, p := range n.paths {
		s = strings.ReplaceAll(s, p[0], p[1])
	}
	n.mu.Unlock()

	// Register 40-char SHAs before applying registered prefix replacements so a
	// 12-char short SHA never splits a 40-char SHA seen later.
	s = reHexSHA40.ReplaceAllStringFunc(s, func(m string) string { return n.register("SHA", m) })

	n.mu.Lock()
	for _, id := range n.prefixes {
		s = strings.ReplaceAll(s, id, n.ids[id])
	}
	n.mu.Unlock()

	s = reLocalDate.ReplaceAllString(s, "Local date at run start: <DATE>; time zone: <TZ>.")
	s = reHostOSArch.ReplaceAllString(s, "Host: <HOST>")
	s = reHostTime.ReplaceAllString(s, "<HOST_TIME>")
	s = reRFC3339.ReplaceAllString(s, "<RFC3339>")
	s = reJSONTsNS.ReplaceAllString(s, "${1}<TS_NS>")
	s = reLastEdited.ReplaceAllString(s, "${1}<TS_SEC>")
	s = reJSONDurMs.ReplaceAllString(s, "")
	s = reGoalViewHash.ReplaceAllStringFunc(s, func(m string) string {
		sub := reGoalViewHash.FindStringSubmatch(m)
		return sub[1] + n.register("CONV_HASH", sub[2])
	})
	s = rePort.ReplaceAllString(s, "127.0.0.1:<PORT>")
	s = rePIDEq.ReplaceAllString(s, "pid=<PID>")
	s = rePIDJSON.ReplaceAllString(s, "${1}<PID>")

	s = reUUID.ReplaceAllStringFunc(s, func(m string) string { return n.register("UUID", m) })
	s = reHexID32.ReplaceAllStringFunc(s, func(m string) string { return n.register("HEX", m) })
	s = reSkillFingerprint.ReplaceAllString(s, "${1}<SKILL_FINGERPRINT>${2}")
	s = rePrefixHash.ReplaceAllStringFunc(s, func(m string) string {
		sub := rePrefixHash.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		return sub[1] + n.register("PREFIX", sub[2]) + sub[3]
	})
	s = reSystemBlocks.ReplaceAllStringFunc(s, func(m string) string {
		sub := reSystemBlocks.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		return sub[1] + n.register("BLOCKS", sub[2]) + sub[3]
	})
	s = reShortSHA.ReplaceAllStringFunc(s, func(m string) string {
		sub := reShortSHA.FindStringSubmatch(m)
		if len(sub) != 4 {
			return m
		}
		return sub[1] + n.register("SHA_SHORT", sub[2]) + sub[3]
	})
	return s
}

func normTS(v int64) string {
	if v == 0 {
		return "0"
	}
	return "<TS_NS>"
}

func normDur(v int64) string {
	if v == 0 {
		return "0"
	}
	return "<DURATION>"
}

type goldenRecorder struct {
	mu      sync.Mutex
	norm    *goldenNormalizer
	entries []string
	reqNum  int
}

func newGoldenRecorder(norm *goldenNormalizer) *goldenRecorder {
	return &goldenRecorder{norm: norm}
}

func (r *goldenRecorder) recordRequest(req provider.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqNum++
	var b strings.Builder
	fmt.Fprintf(&b, "=== PROVIDER_REQUEST #%d ===\n", r.reqNum)
	fmt.Fprintf(&b, "provider=%q model=%q thinking=%q cache_retention=%q conversation=%q context_window=%d\n",
		req.Provider, req.Model, req.Thinking, req.CacheRetention, r.norm.norm(req.Conversation), req.ContextWindow)
	if req.Native == nil {
		fmt.Fprintf(&b, "native=<nil>\n")
	} else {
		fmt.Fprintf(&b, "native=names:%v has_record:%v\n", req.Native.Names, req.Native.Record != nil)
	}
	fmt.Fprintf(&b, "system:\n%s\n--- end system ---\n", r.norm.norm(req.System))
	fmt.Fprintf(&b, "messages (%d):\n", len(req.Messages))
	for i, m := range req.Messages {
		fmt.Fprintf(&b, "  [%d] role=%q owner=%v tool_call_id=%q tool_name=%q arguments=%q",
			i, m.Role, m.Owner, m.ToolCallID, m.ToolName, r.norm.norm(m.Arguments))
		if len(m.ProviderData) > 0 {
			fmt.Fprintf(&b, " provider_data=%s", r.norm.norm(string(m.ProviderData)))
		}
		if len(m.Images) > 0 {
			fmt.Fprintf(&b, " images=%s", r.norm.norm(string(m.Images)))
		}
		if len(m.Audio) > 0 {
			fmt.Fprintf(&b, " audio=%s", r.norm.norm(string(m.Audio)))
		}
		fmt.Fprintf(&b, "\n    text=%q\n", r.norm.norm(m.Text))
	}
	r.entries = append(r.entries, b.String())
}

func (r *goldenRecorder) Observe(ev Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ev.RunID != "" {
		r.norm.register("RUN", ev.RunID)
	}
	if ev.ConversationID != "" {
		r.norm.register("CONV", ev.ConversationID)
	}
	if ev.ChildID != "" {
		r.norm.register("CONV", ev.ChildID)
	}
	if ev.Reply != nil && ev.Reply.ActionID != "" {
		r.norm.register("ACTION", ev.Reply.ActionID)
	}
	var b strings.Builder
	at := "0"
	if !ev.At.IsZero() {
		at = "<TIME>"
	}
	fmt.Fprintf(&b, "EVENT kind=%q conv=%q run=%q role=%q msg_id=%d tool_call_id=%q tool_name=%q status=%q notice=%q failure=%q failed_model=%q bg=%v sections=%v dur=%s at=%s",
		ev.Kind, r.norm.norm(ev.ConversationID), r.norm.norm(ev.RunID), ev.Role, ev.MessageID,
		ev.ToolCallID, ev.ToolName, ev.Status, ev.Notice, ev.Failure, ev.FailedModel,
		ev.Background, ev.Sections, normDur(ev.DurationNS), at)
	if ev.ChildID != "" {
		fmt.Fprintf(&b, " child=%q", r.norm.norm(ev.ChildID))
	}
	if ev.ShellID != "" {
		fmt.Fprintf(&b, " shell=%q", r.norm.norm(ev.ShellID))
	}
	if ev.JobID != "" {
		fmt.Fprintf(&b, " job=%q", r.norm.norm(ev.JobID))
	}
	if ev.OccurrenceID != "" {
		fmt.Fprintf(&b, " occ=%q", r.norm.norm(ev.OccurrenceID))
	}
	if ev.ReminderID != "" {
		fmt.Fprintf(&b, " rem=%q", r.norm.norm(ev.ReminderID))
	}
	if ev.Reply != nil {
		fmt.Fprintf(&b, " reply={kind:%q audience:%q msg_id:%d action_seq:%d action_id:%q target:%d}",
			ev.Reply.Kind, ev.Reply.Audience, ev.Reply.MessageID, ev.Reply.ActionSeq,
			r.norm.norm(ev.Reply.ActionID), ev.Reply.TargetMessageID)
	}
	if ev.Lifecycle != nil {
		fmt.Fprintf(&b, " lifecycle={mode:%q epoch:%d}", ev.Lifecycle.Mode, ev.Lifecycle.Epoch)
	}
	b.WriteByte('\n')
	r.entries = append(r.entries, b.String())
}

func (r *goldenRecorder) note(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.entries = append(r.entries, r.norm.norm(line)+"\n")
}

func (r *goldenRecorder) recordReturn(label, answer string, started bool, err error) {
	errStr := "<nil>"
	if err != nil {
		errStr = r.norm.norm(err.Error())
	}
	r.note(fmt.Sprintf("=== RETURN %s ===\nanswer=%q started=%v error=%q", label, r.norm.norm(answer), started, errStr))
}

func (r *goldenRecorder) recordWarmState(e *Engine) {
	e.mu.Lock()
	w := e.warm
	e.mu.Unlock()
	if w == nil {
		r.note("=== WARM_STATE ===\nwarm=<nil>")
		return
	}
	r.note(fmt.Sprintf("=== WARM_STATE ===\nwarm=present conv=%q epoch=%d inherited=%v revision=%q notes=%q cached=%d binding=%q",
		r.norm.norm(w.req.Conversation), w.state.Epoch, w.inherited, r.norm.norm(w.revision), r.norm.norm(w.notes), w.cached, w.binding))
}

func (r *goldenRecorder) recordDB(t *testing.T, dbPath string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite for dump: %v", err)
	}
	defer func() { _ = db.Close() }()

	// Pre-register conversation, run, action IDs in deterministic order so all references match.
	preReg := func(query, kind string) {
		rows, err := db.Query(query)
		if err != nil {
			return
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var v sql.NullString
			if rows.Scan(&v) == nil && v.Valid && v.String != "" {
				r.norm.register(kind, v.String)
			}
		}
	}
	preReg(`SELECT id FROM conversations ORDER BY rowid`, "CONV")
	preReg(`SELECT id FROM runs ORDER BY rowid`, "RUN")
	preReg(`SELECT id FROM resident_actions ORDER BY seq`, "ACTION")

	var b strings.Builder

	// 1. messages
	b.WriteString("=== DB_MESSAGES ===\n")
	rows, err := db.Query(`SELECT id, conversation_id, role, text, tool_call_id, tool_name, arguments, COALESCE(provider_data,''), COALESCE(images,''), COALESCE(audio,''), COALESCE(source,''), COALESCE(run_id,''), COALESCE(files,''), COALESCE(created_ns,0) FROM messages ORDER BY id`)
	if err != nil {
		t.Fatalf("query messages: %v", err)
	}
	for rows.Next() {
		var id, createdNS int64
		var conv, role, text, tcID, tcName, args, pdata, imgs, aud, src, runID, files string
		if err := rows.Scan(&id, &conv, &role, &text, &tcID, &tcName, &args, &pdata, &imgs, &aud, &src, &runID, &files, &createdNS); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "msg[%d] conv=%q run=%q role=%q tc_id=%q tc_name=%q args=%q src=%q pdata=%q imgs=%q aud=%q files=%q created=%s text=%q\n",
			id, r.norm.norm(conv), r.norm.norm(runID), role, tcID, tcName, r.norm.norm(args),
			r.norm.norm(src), r.norm.norm(pdata), r.norm.norm(imgs), r.norm.norm(aud), r.norm.norm(files),
			normTS(createdNS), r.norm.norm(text))
	}
	_ = rows.Close()

	// 2. runs
	b.WriteString("=== DB_RUNS ===\n")
	runCols := tableColumns(t, db, "runs")
	rows, err = db.Query("SELECT " + strings.Join(runCols, ", ") + " FROM runs ORDER BY rowid")
	if err != nil {
		t.Fatalf("query runs: %v", err)
	}
	for rows.Next() {
		vals := make([]any, len(runCols))
		ptrs := make([]any, len(runCols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(runCols))
		for i, col := range runCols {
			v := vals[i]
			if strings.HasSuffix(col, "_ns") {
				if n, ok := v.(int64); ok {
					parts[i] = fmt.Sprintf("%s=%s", col, normTS(n))
					continue
				}
			}
			switch tv := v.(type) {
			case nil:
				parts[i] = fmt.Sprintf("%s=<nil>", col)
			case []byte:
				parts[i] = fmt.Sprintf("%s=%q", col, r.norm.norm(string(tv)))
			case string:
				parts[i] = fmt.Sprintf("%s=%q", col, r.norm.norm(tv))
			default:
				parts[i] = fmt.Sprintf("%s=%v", col, tv)
			}
		}
		fmt.Fprintf(&b, "run %s\n", strings.Join(parts, " "))
	}
	_ = rows.Close()

	// 3. run_events (kind, status, detail; no times)
	b.WriteString("=== DB_RUN_EVENTS ===\n")
	rows, err = db.Query(`SELECT id, run_id, conversation_id, kind, status, detail FROM run_events ORDER BY id`)
	if err != nil {
		t.Fatalf("query run_events: %v", err)
	}
	for rows.Next() {
		var id int64
		var runID, conv, kind, status, detail string
		if err := rows.Scan(&id, &runID, &conv, &kind, &status, &detail); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "run_event[%d] run=%q conv=%q kind=%q status=%q detail=%q\n",
			id, r.norm.norm(runID), r.norm.norm(conv), kind, status, r.norm.norm(detail))
	}
	_ = rows.Close()

	// 4. state (includes goal records, context projections, memory cursors, kernel checkpoints, etc.)
	b.WriteString("=== DB_STATE ===\n")
	rows, err = db.Query(`SELECT key, value FROM state ORDER BY key`)
	if err != nil {
		t.Fatalf("query state: %v", err)
	}
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			t.Fatal(err)
		}
		if key == "memory_reads.tracking_since" {
			val = "<TS_SEC>"
		}
		fmt.Fprintf(&b, "state[%s]=%s\n", r.norm.norm(key), r.norm.norm(val))
	}
	_ = rows.Close()

	// 5. summaries
	b.WriteString("=== DB_SUMMARIES ===\n")
	rows, err = db.Query(`SELECT id, conversation_id, from_id, through_id, COALESCE(previous_id,0), COALESCE(level,0), model, text, created_ns FROM summaries ORDER BY id`)
	if err != nil {
		t.Fatalf("query summaries: %v", err)
	}
	for rows.Next() {
		var id, fromID, throughID, prevID, level, createdNS int64
		var conv, model, text string
		if err := rows.Scan(&id, &conv, &fromID, &throughID, &prevID, &level, &model, &text, &createdNS); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "summary[%d] conv=%q range=[%d..%d] prev=%d level=%d model=%q created=%s text=%q\n",
			id, r.norm.norm(conv), fromID, throughID, prevID, level, model, normTS(createdNS), r.norm.norm(text))
	}
	_ = rows.Close()

	// 6. resident
	b.WriteString("=== DB_RESIDENT ===\n")
	resCols := tableColumns(t, db, "resident")
	rows, err = db.Query("SELECT " + strings.Join(resCols, ", ") + " FROM resident ORDER BY singleton")
	if err != nil {
		t.Fatalf("query resident: %v", err)
	}
	for rows.Next() {
		vals := make([]any, len(resCols))
		ptrs := make([]any, len(resCols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(resCols))
		for i, col := range resCols {
			v := vals[i]
			if col == "on_since_ns" || strings.HasSuffix(col, "_ns") {
				if n, ok := v.(int64); ok {
					parts[i] = fmt.Sprintf("%s=%s", col, normTS(n))
					continue
				}
			}
			switch tv := v.(type) {
			case nil:
				parts[i] = fmt.Sprintf("%s=<nil>", col)
			case []byte:
				parts[i] = fmt.Sprintf("%s=%q", col, r.norm.norm(string(tv)))
			case string:
				parts[i] = fmt.Sprintf("%s=%q", col, r.norm.norm(tv))
			default:
				parts[i] = fmt.Sprintf("%s=%v", col, tv)
			}
		}
		fmt.Fprintf(&b, "resident %s\n", strings.Join(parts, " "))
	}
	_ = rows.Close()

	// 7. resident_actions
	b.WriteString("=== DB_RESIDENT_ACTIONS ===\n")
	rows, err = db.Query(`SELECT seq, id, conversation_id, run_id, kind, text, COALESCE(target_message_id,0), input_key, audience, created_ns FROM resident_actions ORDER BY seq`)
	if err != nil {
		t.Fatalf("query resident_actions: %v", err)
	}
	for rows.Next() {
		var seq, targetID, createdNS int64
		var id, conv, runID, kind, text, inputKey, audience string
		if err := rows.Scan(&seq, &id, &conv, &runID, &kind, &text, &targetID, &inputKey, &audience, &createdNS); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "action[%d] id=%q conv=%q run=%q kind=%q target=%d input_key=%q audience=%q created=%s text=%q\n",
			seq, r.norm.norm(id), r.norm.norm(conv), r.norm.norm(runID), kind, targetID,
			r.norm.norm(inputKey), audience, normTS(createdNS), r.norm.norm(text))
	}
	_ = rows.Close()

	r.mu.Lock()
	r.entries = append(r.entries, b.String())
	r.mu.Unlock()
}

func tableColumns(t *testing.T, db *sql.DB, table string) []string {
	t.Helper()
	rows, err := db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		cols = append(cols, name)
	}
	return cols
}

func (r *goldenRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.entries, "")
}

type goldenProvider struct {
	rec  *goldenRecorder
	fn   func(context.Context, int, provider.Request) (provider.Result, error)
	mu   sync.Mutex
	call int
}

var _ provider.Prewarmer = (*goldenProvider)(nil)

func (p *goldenProvider) Complete(ctx context.Context, req provider.Request) (provider.Result, error) {
	p.rec.recordRequest(req)
	p.mu.Lock()
	p.call++
	n := p.call
	p.mu.Unlock()
	return p.fn(ctx, n, req)
}

func (p *goldenProvider) Prewarm(_ context.Context, _ provider.Request, _ string, _ time.Time) (provider.Usage, error) {
	return provider.Usage{Input: 20, TotalTokens: 6020, CacheRead: 6000}, nil
}

type goldenOpts struct {
	noContext   bool
	noMemory    bool
	realMemory  bool
	withTasks   bool
	withSkills  bool
	withKernel  bool
	withBoard   bool
	withHarness bool
	contextCfg  *contextmanager.Config
	summarize   contextmanager.SummarizeFunc
	cfgMutate   func(*Config)
}

type goldenEnv struct {
	t              *testing.T
	dir            string
	dbPath         string
	e              *Engine
	db             *store.Store
	mem            *memory.Memory
	fakeMem        *stepMemory
	rec            *goldenRecorder
	norm           *goldenNormalizer
	prov           *goldenProvider
	summarizeCalls int
	convID         string
}

// The recordings hold token estimates made from byte counts, so the text that
// changes with the day, timezone, and platform is balanced by other text of the prompt.
func goldenSystem(name string) string {
	const recordedClock = "2026-12-25 (Friday); time zone: CET (UTC+01:00)"
	now := time.Now()
	actualClock := now.Format("2006-01-02 (Monday)") + "; time zone: " + now.Format("MST (UTC-07:00)")
	size := len(name) + len(recordedClock) - len(actualClock)
	stem, _, _ := strings.Cut(name, "_")
	if size < len(stem) {
		size = len(stem)
	}
	return stem + strings.Repeat("_", size-len(stem))
}

func newGoldenEnv(t *testing.T, opts goldenOpts, fn func(context.Context, int, provider.Request) (provider.Result, error)) *goldenEnv {
	t.Helper()
	python := os.Getenv("STEAD_TEST_PYTHON")
	if opts.withKernel && python == "" {
		t.Skip("set STEAD_TEST_PYTHON to CPython >=3.11")
	}
	dir := t.TempDir()
	repoRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	const fixedPathLen = 200
	workDir := fixedLenDir(t, dir, "work", fixedPathLen)
	pyDirAlias := fixedLenSymlink(t, dir, "pydir", filepath.Join(repoRoot, "python"), fixedPathLen-len("/stead_repl.py"))
	script := filepath.Join(pyDirAlias, "stead_repl.py")
	pythonLen := fixedPathLen + len("darwin/arm64") - len(runtime.GOOS+"/"+runtime.GOARCH)
	pythonPath := fixedLenDummy(dir, "python", pythonLen)
	if opts.withKernel {
		pythonPath = fixedLenSymlink(t, dir, "python", python, pythonLen)
	}
	dbPath := filepath.Join(dir, "state.sqlite")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	norm := newGoldenNormalizer(dir, python, repoRoot)
	norm.addPathAlias(goldenSystem("BASE_SYSTEM"), "BASE_SYSTEM")
	norm.addPathAlias(goldenSystem("CHILD_SYSTEM"), "CHILD_SYSTEM")
	norm.addPathAlias(workDir, "<WORKDIR>")
	norm.addPathAlias(pythonPath, "<PYTHON>")
	norm.addPathAlias(pyDirAlias, "<REPO>/python")
	rec := newGoldenRecorder(norm)
	prov := &goldenProvider{rec: rec, fn: fn}

	cfg := Config{
		Provider:         "test",
		Model:            "test-model",
		System:           goldenSystem("BASE_SYSTEM"),
		ChildSystem:      goldenSystem("CHILD_SYSTEM"),
		ResidentSystem:   "RESIDENT_SYSTEM",
		WorkingDirectory: workDir,
		Python:           pythonPath,
		KernelScript:     script,
		ContextWindow:    12000,
		CacheRetention:   "short",
		Thinking:         "low",
	}
	if opts.withBoard {
		home := filepath.Join(dir, "home")
		if err := os.MkdirAll(home, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg.BoardHome = home
	}
	if opts.cfgMutate != nil {
		opts.cfgMutate(&cfg)
	}

	env := &goldenEnv{
		t:      t,
		dir:    dir,
		dbPath: dbPath,
		db:     db,
		rec:    rec,
		norm:   norm,
		prov:   prov,
	}

	e := &Engine{
		Store:    db,
		Provider: prov,
		Observer: rec,
		Config:   cfg,
	}

	var memSrc contextmanager.Source
	if !opts.noMemory {
		if opts.realMemory {
			memDir := filepath.Join(dir, "memory")
			mem, err := memory.Open(memDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := mem.Init(context.Background()); err != nil {
				t.Fatal(err)
			}
			if rev, err := mem.Revision(context.Background()); err == nil {
				norm.register("SHA", rev)
			}
			e.Memory = mem
			env.mem = mem
			memSrc = memorySource{e}
		} else {
			env.fakeMem = &stepMemory{revision: "1111111111111111111111111111111111111111"}
			memSrc = env.fakeMem
		}
	}

	if !opts.noContext {
		ccfg := contextmanager.Config{
			ContextTokens:        12000,
			ReservedOutputTokens: 200,
			SafetyTokens:         100,
			SummaryBytes:         300,
			Model:                cfg.Provider + "/" + cfg.Model,
		}
		if opts.contextCfg != nil {
			ccfg = *opts.contextCfg
		}
		sumFn := opts.summarize
		if sumFn == nil {
			sumFn = func(_ context.Context, prompt string) (string, error) {
				env.summarizeCalls++
				return fmt.Sprintf("SUMMARY#%d(prompt_len=%d)", env.summarizeCalls, len(prompt)), nil
			}
		}
		cm, err := contextmanager.New(memSrc, db, sumFn, ccfg)
		if err != nil {
			t.Fatal(err)
		}
		e.Context = cm
	}

	if opts.withSkills {
		fixedSkillsHome := filepath.Join(os.TempDir(), "stead-golden-skills-home")
		_ = os.RemoveAll(fixedSkillsHome)
		if err := os.MkdirAll(fixedSkillsHome, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(fixedSkillsHome) })
		norm.paths = append([][2]string{{fixedSkillsHome, "<TMPDIR>/agent"}}, norm.paths...)
		sm, err := skills.New(skills.Config{AgentHome: fixedSkillsHome})
		if err != nil {
			t.Fatal(err)
		}
		e.Skills = sm
	}
	if opts.withHarness {
		if err := e.ConfigureHarness(); err != nil {
			t.Fatal(err)
		}
	}

	if opts.withTasks {
		e.ValidateModel = func(context.Context, string, string, string) error { return nil }
		tasksPath := filepath.Join(dir, "tasks.sqlite")
		ts, err := tasks.Open(tasks.Config{
			Path:               tasksPath,
			Engine:             e,
			ResidentEpoch:      e.ResidentEpochAt,
			DeleteConversation: func(context.Context, string) error { return nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		e.Tasks = ts
		t.Cleanup(func() { _ = ts.Close() })
	}

	env.e = e
	t.Cleanup(func() {
		_ = e.Close()
		_ = db.Close()
	})
	return env
}

func assertGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "run_golden", name+".golden")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s (run with -update to create): %v", path, err)
	}
	want := string(wantBytes)
	if got != want {
		t.Fatalf("golden mismatch for %s:\n%s", name, firstDiff(want, got))
	}
}

func firstDiff(want, got string) string {
	wl := strings.Split(want, "\n")
	gl := strings.Split(got, "\n")
	maxL := max(len(wl), len(gl))
	for i := 0; i < maxL; i++ {
		var w, g string
		if i < len(wl) {
			w = wl[i]
		}
		if i < len(gl) {
			g = gl[i]
		}
		if w != g {
			return fmt.Sprintf("first diff at line %d:\n  want: %q\n   got: %q\n(want lines=%d, got lines=%d)", i+1, w, g, len(wl), len(gl))
		}
	}
	return "length mismatch"
}

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := imagepkg.NewRGBA(imagepkg.Rect(0, 0, 1, 1))
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func waitPrepIdle(t *testing.T, e *Engine, id string) {
	t.Helper()
	reviewWait(t, func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		s := e.sessions[id]
		return s == nil || (!s.prep && len(s.gate) == 0)
	})
}

func TestRunGolden(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(t *testing.T) string
	}{
		// --- Ordinary conversation scenarios ---
		{"ordinary_plain_answer", scenarioOrdinaryPlainAnswer},
		{"ordinary_two_tool_cells_with_error", scenarioOrdinaryTwoToolCellsWithError},
		{"ordinary_skill_source_changed", scenarioOrdinarySkillSourceChanged},
		{"ordinary_steering_task_before_tool_batch", scenarioOrdinarySteeringTaskBeforeToolBatch},
		{"ordinary_steering_task_before_final", scenarioOrdinarySteeringTaskBeforeFinal},
		{"ordinary_steering_next_before_tool_batch", scenarioOrdinarySteeringNextBeforeToolBatch},
		{"ordinary_steering_next_before_final", scenarioOrdinarySteeringNextBeforeFinal},
		{"ordinary_goal_continuation", scenarioOrdinaryGoalContinuation},
		{"ordinary_goal_step_limit", scenarioOrdinaryGoalStepLimit},
		{"ordinary_goal_budget_limit", scenarioOrdinaryGoalBudgetLimit},
		{"ordinary_goal_waiting_for_work", scenarioOrdinaryGoalWaitingForWork},
		{"ordinary_goal_text_continuation_limit", scenarioOrdinaryGoalTextContinuationLimit},
		{"ordinary_max_steps", scenarioOrdinaryMaxSteps},
		{"ordinary_stop_during_model", scenarioOrdinaryStopDuringModel},
		{"ordinary_stop_during_cell", scenarioOrdinaryStopDuringCell},
		{"ordinary_provider_error", scenarioOrdinaryProviderError},
		{"ordinary_overflow_then_success", scenarioOrdinaryOverflowThenSuccess},
		{"ordinary_overflow_twice", scenarioOrdinaryOverflowTwice},
		{"ordinary_overflow_tool_then_overflow", scenarioOrdinaryOverflowToolThenOverflow},
		{"ordinary_compaction_pending", scenarioOrdinaryCompactionPending},
		{"ordinary_native_tools", scenarioOrdinaryNativeTools},
		{"ordinary_kernel_start_failure", scenarioOrdinaryKernelStartFailure},
		{"ordinary_invalid_tool_batch", scenarioOrdinaryInvalidToolBatch},
		{"ordinary_duplicate_tool_batch", scenarioOrdinaryDuplicateToolBatch},
		{"ordinary_owner_images", scenarioOrdinaryOwnerImages},
		{"ordinary_child_agent", scenarioOrdinaryChildAgent},
		{"ordinary_try_respond_busy_gate", scenarioOrdinaryTryRespondBusyGate},
		{"ordinary_closed_engine", scenarioOrdinaryClosedEngine},
		{"ordinary_stopping_conversation", scenarioOrdinaryStoppingConversation},
		{"ordinary_no_context_manager", scenarioOrdinaryNoContextManager},
		{"ordinary_no_memory", scenarioOrdinaryNoMemory},

		// --- Resident scenarios ---
		{"resident_plain_autoreply_on", scenarioResidentPlainAutoReplyOn},
		{"resident_plain_autoreply_off", scenarioResidentPlainAutoReplyOff},
		{"resident_tool_cell", scenarioResidentToolCell},
		{"resident_explicit_reply_react", scenarioResidentExplicitReplyReact},
		{"resident_memory_changed_idle", scenarioResidentMemoryChangedIdle},
		{"resident_memory_changed_during_run", scenarioResidentMemoryChangedDuringRun},
		{"resident_memory_changed_between_build_and_request", scenarioResidentMemoryChangedBetweenBuildAndRequest},
		{"resident_overflow_then_fold", scenarioResidentOverflowThenFold},
		{"resident_turned_off_during_model", scenarioResidentTurnedOffDuringModel},
		{"resident_turned_off_during_model_with_goal", scenarioResidentTurnedOffDuringModelWithGoal},
		{"resident_turned_off_before_step", scenarioResidentTurnedOffBeforeStep},
		{"resident_turned_off_before_admission", scenarioResidentTurnedOffBeforeAdmission},
		{"resident_stale_epoch_slack", scenarioResidentStaleEpochSlack},
		{"resident_routing_backup_note", scenarioResidentRoutingBackupNote},
		{"resident_warm_candidate_accepted", scenarioResidentWarmCandidateAccepted},
		{"resident_warm_candidate_refused", scenarioResidentWarmCandidateRefused},
		{"resident_handoff_preparation", scenarioResidentHandoffPreparation},
		{"resident_goal", scenarioResidentGoal},
		{"resident_prompt_changed_between_runs", scenarioResidentPromptChangedBetweenRuns},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			got := sc.run(t)
			assertGolden(t, sc.name, got)
		})
	}
}

// --- Ordinary conversation scenarios ---

func scenarioOrdinaryPlainAnswer(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:        "Hello back.",
			ServedModel: "test-model-served",
			Usage:       &provider.Usage{Input: 100, Output: 12, TotalTokens: 112, CacheRead: 40, CacheWrite: 10},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Hello")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryTwoToolCellsWithError(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				Text: "Running two cells.",
				ToolCalls: []provider.ToolCall{
					reviewCell("tc-1", "x = 21 * 2\nprint(x)\nx"),
					reviewCell("tc-2", "import sys\nsys.tracebacklimit = 0\n1 / 0"),
				},
				Usage: &provider.Usage{Input: 80, Output: 20, TotalTokens: 100},
			}, nil
		case 2:
			return provider.Result{
				Text:  "First cell returned 42, second raised ZeroDivisionError.",
				Usage: &provider.Usage{Input: 120, Output: 15, TotalTokens: 135},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Run two cells")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinarySkillSourceChanged(t *testing.T) string {
	ctx := context.Background()
	var skillInitPath string
	source := "async def run(value): return value + 1\n"
	env := newGoldenEnv(t, goldenOpts{withKernel: true, withSkills: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("tc-warm", "val = 10\nawait golden_skill(val)")}}, nil
		case 2:
			if err := os.WriteFile(skillInitPath, []byte("async def run(value): return value + 2\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("tc-stale", "val = 999\nawait golden_skill(val)")}}, nil
		case 3:
			return provider.Result{Text: "Skill source changed; cell skipped."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	sk, err := env.e.Skills.Scaffold("golden-skill", "Golden test skill", true)
	if err != nil {
		t.Fatal(err)
	}
	skillInitPath = sk.Python.InitPath
	if err := os.WriteFile(skillInitPath, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Use skill")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinarySteeringTaskBeforeToolBatch(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	env = newGoldenEnv(t, goldenOpts{withTasks: true, withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			if _, err := env.e.Tasks.EnqueueWithMode(ctx, convID, "steer-key-1", "Actually do B instead", "steer", store.Source{Kind: "owner"}); err != nil {
				t.Fatal(err)
			}
			return provider.Result{
				Text:      "Stale tool plan",
				ToolCalls: []provider.ToolCall{reviewCell("tc-discarded", "print('must not run')")},
			}, nil
		case 2:
			return provider.Result{Text: "Done B instead."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	ans, err := env.e.respond(ctx, id, "Do A", nil, nil, "primary-key-1")
	env.rec.recordReturn("respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinarySteeringTaskBeforeFinal(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	env = newGoldenEnv(t, goldenOpts{withTasks: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			if _, err := env.e.Tasks.EnqueueWithMode(ctx, convID, "steer-key-final", "Wait, also include C", "steer", store.Source{Kind: "owner"}); err != nil {
				t.Fatal(err)
			}
			return provider.Result{Text: "Stale final answer"}, nil
		case 2:
			return provider.Result{Text: "Final answer including C."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	ans, err := env.e.respond(ctx, id, "Answer A", nil, nil, "primary-key-final")
	env.rec.recordReturn("respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinarySteeringNextBeforeToolBatch(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	steeredOnce := false
	env = newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				Text:      "Stale tool batch",
				ToolCalls: []provider.ToolCall{reviewCell("tc-next-discarded", "print('must not run')")},
			}, nil
		case 2:
			return provider.Result{Text: "Handled next steering before tool batch."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	nextCalls := 0
	next := func(ctx context.Context, run string, closing bool) (bool, error) {
		nextCalls++
		env.rec.note(fmt.Sprintf("NEXT_CALLBACK call=%d closing=%v", nextCalls, closing))
		if nextCalls == 2 && !steeredOnce {
			steeredOnce = true
			msgID, err := env.e.Store.AppendRunMessage(ctx, run, "next-steer-1", store.Message{Role: "user", Text: "Steered via next before tool", Source: store.Source{Kind: "owner"}})
			if err != nil {
				return false, err
			}
			env.e.observeMessages(convID, run, []store.Message{{ID: msgID, Role: "user"}})
			return true, nil
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Start", nil, nil, "primary-next-1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinarySteeringNextBeforeFinal(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	steeredOnce := false
	env = newGoldenEnv(t, goldenOpts{}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{Text: "Stale final via next"}, nil
		case 2:
			return provider.Result{Text: "Final after next steering."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	nextCalls := 0
	next := func(ctx context.Context, run string, closing bool) (bool, error) {
		nextCalls++
		env.rec.note(fmt.Sprintf("NEXT_CALLBACK call=%d closing=%v", nextCalls, closing))
		if closing && !steeredOnce {
			steeredOnce = true
			msgID, err := env.e.Store.AppendRunMessage(ctx, run, "next-steer-final", store.Message{Role: "user", Text: "Steered via next before final", Source: store.Source{Kind: "owner"}})
			if err != nil {
				return false, err
			}
			env.e.observeMessages(convID, run, []store.Message{{ID: msgID, Role: "user"}})
			return true, nil
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Start", nil, nil, "primary-next-final", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryGoalContinuation(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	env = newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{Text: "Working on step 1.", Usage: &provider.Usage{Input: 50, Output: 10, TotalTokens: 60}}, nil
		case 2:
			if _, err := env.e.completeGoal(ctx, convID, true); err != nil {
				t.Fatal(err)
			}
			return provider.Result{Text: "Goal achieved.", Usage: &provider.Usage{Input: 70, Output: 10, TotalTokens: 80}}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	if _, err := env.e.createGoal(ctx, id, "Complete the two-step goal", 0, true); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Go")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryGoalStepLimit(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		withHarness: true,
		cfgMutate:   func(c *Config) { c.MaxSteps = 2 },
	}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: fmt.Sprintf("Still working (%d).", call)}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.createGoal(ctx, id, "Goal that hits step limit", 0, true); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Go")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryGoalBudgetLimit(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:  fmt.Sprintf("Step %d", call),
			Usage: &provider.Usage{Input: 800, Output: 300, TotalTokens: 1100},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.createGoal(ctx, id, "Goal with 1000 token budget", 1000, true); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Go")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryGoalWaitingForWork(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withHarness: true, withTasks: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Waiting for child agent to finish."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.createGoal(ctx, id, "Wait for child", 0, true); err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.Tasks.Spawn(ctx, id, "helper", "do background work"); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Check")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryGoalTextContinuationLimit(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: fmt.Sprintf("Text only step %d", call)}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.createGoal(ctx, id, "Never finishes with text only", 0, true); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Go")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryMaxSteps(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		withKernel: true,
		cfgMutate:  func(c *Config) { c.MaxSteps = 2 },
	}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:      fmt.Sprintf("Tool step %d", call),
			ToolCalls: []provider.ToolCall{reviewCell(fmt.Sprintf("tc-%d", call), fmt.Sprintf("%d + 1", call))},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Loop")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryStopDuringModel(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	env = newGoldenEnv(t, goldenOpts{}, func(callCtx context.Context, _ int, _ provider.Request) (provider.Result, error) {
		if err := env.e.Cancel(convID); err != nil {
			t.Fatal(err)
		}
		<-callCtx.Done()
		return provider.Result{}, callCtx.Err()
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	ans, err := env.e.Respond(ctx, id, "Stop me during model")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryStopDuringCell(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	var marker string
	cancelDone := make(chan struct{})
	env = newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		if call != 1 {
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
		go func() {
			defer close(cancelDone)
			reviewWait(t, func() bool {
				_, err := os.Stat(marker)
				return err == nil
			})
			_ = env.e.Cancel(convID)
		}()
		markerJSON, _ := json.Marshal(marker)
		code := "from pathlib import Path\nimport time\nPath(" + string(markerJSON) + ").write_text('started')\ntime.sleep(5)"
		return provider.Result{
			ToolCalls: []provider.ToolCall{reviewCell("tc-sleep", code)},
		}, nil
	})
	marker = filepath.Join(env.dir, "cell-started")
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	ans, err := env.e.Respond(ctx, id, "Stop during cell")
	<-cancelDone
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryProviderError(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{}, errors.New("upstream provider unavailable")
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Fail please")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryOverflowThenSuccess(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{}, provider.ErrRequestTooLarge
		case 2:
			return provider.Result{Text: "Recovered after overflow compaction."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Seed enough messages so CompactOverflow has something to compact.
	seed := []store.Message{
		{Role: "user", Text: strings.Repeat("old user context ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant context ", 20), Source: assistantSource},
		{Role: "user", Text: strings.Repeat("second turn user ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("second turn assistant ", 20), Source: assistantSource},
	}
	if _, err := env.e.Store.AppendBatch(ctx, id, seed); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Trigger overflow once")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryOverflowTwice(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{}, provider.ErrRequestTooLarge
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed := []store.Message{
		{Role: "user", Text: strings.Repeat("old user context ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant context ", 20), Source: assistantSource},
		{Role: "user", Text: strings.Repeat("second turn user ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("second turn assistant ", 20), Source: assistantSource},
	}
	if _, err := env.e.Store.AppendBatch(ctx, id, seed); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Trigger overflow twice")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryCompactionPending(t *testing.T) string {
	ctx := context.Background()
	ccfg := contextmanager.Config{
		ContextTokens:        12000,
		ReservedOutputTokens: 200,
		SafetyTokens:         100,
		TailTokens:           1,
		SummaryBytes:         300,
		Model:                "test/test-model",
	}
	env := newGoldenEnv(t, goldenOpts{contextCfg: &ccfg}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Answered after pending compaction."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed := []store.Message{
		{Role: "user", Text: "Earlier question 1", Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: "Earlier answer 1", Source: assistantSource},
		{Role: "user", Text: "Earlier question 2", Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: "Earlier answer 2", Source: assistantSource},
	}
	if _, err := env.e.Store.AppendBatch(ctx, id, seed); err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.requestCompaction(ctx, id, "keep decisions"); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "New question after pending compaction")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryNativeTools(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	env = newGoldenEnv(t, goldenOpts{
		withTasks: true,
		cfgMutate: func(c *Config) {
			c.Provider = provider.ClaudeCLIProvider
			c.Model = "sonnet"
		},
	}, func(_ context.Context, call int, req provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			// Enqueue a steering message before the next request allows the native tool.
			if _, err := env.e.Tasks.EnqueueWithMode(ctx, convID, "native-steer-1", "Hold on, check detail X first", "steer", store.Source{Kind: "owner"}); err != nil {
				t.Fatal(err)
			}
			return provider.Result{
				Text:       "Requesting native tool.",
				NativeRows: []provider.Message{{Role: "user", Text: "[host context] native tool requested: {}"}},
			}, nil
		case 2:
			if err := req.Native.Record(provider.Message{Role: "user", Text: "[host context] native tool allowed: {}"}); err != nil {
				return provider.Result{}, err
			}
			if err := req.Native.Record(provider.Message{Role: "user", Text: "[host context] native tool finished: {}"}); err != nil {
				return provider.Result{}, err
			}
			return provider.Result{Text: "Native tool done after reading steer."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	if err := env.e.SetNativeTool(ctx, id, "Artifact", true, nil); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.respond(ctx, id, "Publish artifact", nil, nil, "primary-native-1")
	env.rec.recordReturn("respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryKernelStartFailure(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		cfgMutate: func(c *Config) {
			c.Python = "/nonexistent-python-binary-for-golden-test"
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			ToolCalls: []provider.ToolCall{reviewCell("tc-fail-start", "1 + 1")},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Run python with bad binary")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryInvalidToolBatch(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			ToolCalls: []provider.ToolCall{{ID: "tc-bad", Name: "unknown_tool", Arguments: json.RawMessage(`{}`)}},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Invalid tool")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryDuplicateToolBatch(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			ToolCalls: []provider.ToolCall{
				reviewCell("tc-dup", "1"),
				reviewCell("tc-dup", "2"),
			},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Duplicate tool IDs")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryOwnerImages(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "I see the 1x1 PNG image."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("p", max(0, 150-len(env.dir)))
	imgPath := filepath.Join(env.dir, pad+"-tiny.png")
	env.norm.paths = append([][2]string{{imgPath, "<TMPDIR>/tiny.png"}}, env.norm.paths...)
	if err := os.WriteFile(imgPath, tinyPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.RespondWithAttachments(ctx, id, "What is in this image?", []input.Attachment{{Path: imgPath, Name: "tiny.png", MIME: "image/png"}})
	env.rec.recordReturn("RespondWithAttachments", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryChildAgent(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withTasks: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Child report complete."}, nil
	})
	parentID, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := env.e.Tasks.Spawn(ctx, parentID, "worker-1", "do the subtask")
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, child.ID, "Execute brief")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryTryRespondBusyGate(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Should not run"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := env.e.get(id)
	s.gate <- struct{}{}
	defer func() { <-s.gate }()
	ans, started, err := env.e.TryRespondInput(ctx, id, "busy-key", "Hello busy")
	env.rec.recordReturn("TryRespondInput", ans, started, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryClosedEngine(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Should not run"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.e.Close(); err != nil {
		t.Fatal(err)
	}
	ans, started, err := env.e.respondAdmitted(ctx, id, "After close", nil, nil, "", nil, false)
	env.rec.recordReturn("respondAdmitted", ans, started, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryStoppingConversation(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Should not run"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	env.e.mu.Lock()
	if env.e.stopping == nil {
		env.e.stopping = map[string]int{}
	}
	env.e.stopping[id] = 1
	env.e.mu.Unlock()
	defer func() {
		env.e.mu.Lock()
		delete(env.e.stopping, id)
		env.e.mu.Unlock()
	}()
	ans, started, err := env.e.respondAdmitted(ctx, id, "While stopping", nil, nil, "", nil, false)
	env.rec.recordReturn("respondAdmitted(try=false)", ans, started, err)
	ans2, started2, err2 := env.e.TryRespondInput(ctx, id, "k-stop", "While stopping try")
	env.rec.recordReturn("TryRespondInput(try=true)", ans2, started2, err2)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryNoContextManager(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{noContext: true, realMemory: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Answer without context manager."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Hello without context")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryNoMemory(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{noContext: true, noMemory: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Answer without memory."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Hello without memory")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

// --- Resident scenarios ---

func createGoldenResident(t *testing.T, env *goldenEnv, mutate func(*store.ResidentSettings)) (string, store.ResidentState) {
	t.Helper()
	ctx := context.Background()
	id, err := env.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state, err := env.e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		next := state.Settings
		mutate(&next)
		if next.FoldTokens != state.Settings.FoldTokens && next.FoldTargetTokens != state.Settings.FoldTargetTokens {
			step1 := state.Settings
			step1.FoldTargetTokens = 0
			if err := env.e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, step1); err != nil {
				t.Fatal(err)
			}
			state, err = env.e.Store.Resident(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			step2 := next
			step2.FoldTargetTokens = 0
			if err := env.e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, step2); err != nil {
				t.Fatal(err)
			}
			state, err = env.e.Store.Resident(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
		}
		if err := env.e.Store.UpdateResidentSettings(ctx, id, state.Epoch, state.Settings, next); err != nil {
			t.Fatal(err)
		}
		state, err = env.e.Store.Resident(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
	}
	return id, state
}

func scenarioResidentPlainAutoReplyOn(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:  "Resident reply (auto on).",
			Usage: &provider.Usage{Input: 120, Output: 14, TotalTokens: 134},
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	ans, err := env.e.Respond(ctx, id, "Hi resident")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordWarmState(env.e)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentPlainAutoReplyOff(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:  "Internal resident thought (auto off).",
			Usage: &provider.Usage{Input: 120, Output: 14, TotalTokens: 134},
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = false
	})
	ans, err := env.e.Respond(ctx, id, "Hi resident manual")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordWarmState(env.e)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentToolCell(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				Text:      "Computing.",
				ToolCalls: []provider.ToolCall{reviewCell("tc-res-1", "6 * 7")},
				Usage:     &provider.Usage{Input: 100, Output: 20, TotalTokens: 120},
			}, nil
		case 2:
			return provider.Result{
				Text:  "Answer is 42.",
				Usage: &provider.Usage{Input: 140, Output: 12, TotalTokens: 152},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	ans, err := env.e.Respond(ctx, id, "Compute 6*7")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentExplicitReplyReact(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				ToolCalls: []provider.ToolCall{
					reviewCell("tc-act-1", `stead.resident.react(emoji="thumbsup")`),
					reviewCell("tc-act-2", `stead.resident.reply(text="Explicit resident reply!")`),
				},
				Usage: &provider.Usage{Input: 110, Output: 25, TotalTokens: 135},
			}, nil
		case 2:
			return provider.Result{
				Text:  "Done.",
				Usage: &provider.Usage{Input: 160, Output: 8, TotalTokens: 168},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	ans, err := env.e.Respond(ctx, id, "Acknowledge explicitly")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentMemoryChangedIdle(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{realMemory: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:  fmt.Sprintf("Reply %d.", call),
			Usage: &provider.Usage{Input: 150, Output: 10, TotalTokens: 160},
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	ans1, err1 := env.e.Respond(ctx, id, "First turn")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#1", ans1, true, err1)

	// Commit a memory change while Resident is idle.
	if err := env.mem.Write(ctx, "facts/idle.md", "Changed while idle.\n", "idle edit"); err != nil {
		t.Fatal(err)
	}
	ans2, err2 := env.e.Respond(ctx, id, "Second turn after idle edit")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#2", ans2, true, err2)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentMemoryChangedDuringRun(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	env = newGoldenEnv(t, goldenOpts{realMemory: true, withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				ToolCalls: []provider.ToolCall{reviewCell("tc-mem-1", "1 + 1")},
				Usage:     &provider.Usage{Input: 120, Output: 15, TotalTokens: 135},
			}, nil
		case 2:
			return provider.Result{
				Text:  "Saw memory update on step 2.",
				Usage: &provider.Usage{Input: 170, Output: 12, TotalTokens: 182},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	// Intercept after first tool call by committing memory during step 1's provider call?
	// Even cleaner: commit during call 1 (before step 2 runs reconcileMemory).
	origFn := env.prov.fn
	env.prov.fn = func(callCtx context.Context, call int, req provider.Request) (provider.Result, error) {
		if call == 1 {
			if err := env.mem.Write(callCtx, "facts/during.md", "Changed during run.\n", "mid-run edit"); err != nil {
				t.Fatal(err)
			}
		}
		return origFn(callCtx, call, req)
	}
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	ans, err := env.e.Respond(ctx, id, "Run with mid-run memory change")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentMemoryChangedBetweenBuildAndRequest(t *testing.T) string {
	ctx := context.Background()
	// Trigger reconcileBuiltMemory rebuild: a live memory-update row is swallowed by a fold
	// during BuildStep, so reconcileBuiltMemory writes a cumulative memory update row and rebuilds.
	env := newGoldenEnv(t, goldenOpts{realMemory: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		if call == 4 {
			return provider.Result{}, provider.ErrRequestTooLarge
		}
		return provider.Result{
			Text: fmt.Sprintf("Reply %d.", call),
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.BudgetTokens = 6000
		s.TailTokens = 100
		s.SegmentTokens = 120
		s.FoldTokens = 50
		s.FoldTargetTokens = 50
	})
	// Turn 1 pins the initial memory snapshot.
	ans1, err1 := env.e.Respond(ctx, id, "Turn 1")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#1", ans1, true, err1)

	// Commit while idle -> Turn 2 writes a live memory-update row before Turn 2 input.
	if err := env.mem.Write(ctx, "facts/swallow.md", "Note that will be folded.\n", "swallow edit"); err != nil {
		t.Fatal(err)
	}
	ans2, err2 := env.e.Respond(ctx, id, strings.Repeat("turn two filler text ", 25))
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#2", ans2, true, err2)

	// Turn 3 and Turn 4 push the live memory-update row into a fold during BuildStep,
	// triggering reconcileBuiltMemory to restate it cumulatively and rebuild context.
	ans3, err3 := env.e.Respond(ctx, id, strings.Repeat("turn three filler text ", 25))
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#3", ans3, true, err3)

	ans4, err4 := env.e.Respond(ctx, id, strings.Repeat("turn four filler text ", 25))
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#4", ans4, true, err4)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentOverflowThenFold(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{}, provider.ErrRequestTooLarge
		case 2:
			return provider.Result{
				Text:  "Recovered after Resident overflow fold.",
				Usage: &provider.Usage{Input: 200, Output: 15, TotalTokens: 215},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.BudgetTokens = 2000
		s.TailTokens = 100
		s.SegmentTokens = 80
		s.FoldTokens = 40
		s.FoldTargetTokens = 40
	})
	seed := []store.Message{
		{Role: "user", Text: strings.Repeat("older resident user msg ", 25), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("older resident assistant msg ", 25), Source: assistantSource},
		{Role: "user", Text: strings.Repeat("second resident user msg ", 25), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("second resident assistant msg ", 25), Source: assistantSource},
	}
	if _, err := env.e.Store.AppendBatch(ctx, id, seed); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Trigger resident overflow")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentTurnedOffDuringModel(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	var epoch int64
	env = newGoldenEnv(t, goldenOpts{withBoard: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		if call == 1 {
			if err := env.e.BeginResidentStop(ctx, resID, epoch); err != nil {
				t.Fatal(err)
			}
		}
		return provider.Result{
			Text:  "Final answer kept while turning off.",
			Usage: &provider.Usage{Input: 100, Output: 10, TotalTokens: 110},
		}, nil
	})
	id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	resID, epoch = id, st.Epoch
	ans, err := env.e.Respond(ctx, id, "Turn off while answering")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentTurnedOffBeforeStep(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	var epoch int64
	env = newGoldenEnv(t, goldenOpts{withBoard: true, withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			if err := env.e.BeginResidentStop(ctx, resID, epoch); err != nil {
				t.Fatal(err)
			}
			return provider.Result{
				Text:      "Running one cell before stop takes effect at step 2.",
				ToolCalls: []provider.ToolCall{reviewCell("tc-before-stop", "1 + 2")},
				Usage:     &provider.Usage{Input: 100, Output: 15, TotalTokens: 115},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	resID, epoch = id, st.Epoch
	ans, err := env.e.Respond(ctx, id, "Tool then stop before next step")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentTurnedOffBeforeAdmission(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withBoard: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Should not run"}, nil
	})
	id, st := createGoldenResident(t, env, nil)
	if err := env.e.BeginResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := env.e.FinishResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Message while Off")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentStaleEpochSlack(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withBoard: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Should not run"}, nil
	})
	id, st := createGoldenResident(t, env, nil)
	// Turn Off and back On so epoch advances from 1 to 2.
	if err := env.e.BeginResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := env.e.FinishResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := env.e.StartResident(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	staleCtx := input.WithResidentEpoch(ctx, st.Epoch)
	ans, err := env.e.Respond(staleCtx, id, "Stale Slack message from epoch 1")
	env.rec.recordReturn("Respond(staleEpoch)", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentRoutingBackupNote(t *testing.T) string {
	ctx := context.Background()
	// Use a deterministic temp path for BoardHome so the routing backup path
	// embedded in system produces identical systemMeasure/prefix hashes across runs.
	fixedHome := filepath.Join(os.TempDir(), "stead-golden-routing-home")
	_ = os.RemoveAll(fixedHome)
	if err := os.MkdirAll(fixedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(fixedHome) })
	env := newGoldenEnv(t, goldenOpts{
		cfgMutate: func(c *Config) { c.BoardHome = fixedHome },
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:  "Noted the routing backup.",
			Usage: &provider.Usage{Input: 130, Output: 12, TotalTokens: 142},
		}, nil
	})
	env.norm.paths = append([][2]string{{fixedHome, "<TMPDIR>/home"}}, env.norm.paths...)
	id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.Slack = store.ResidentSlack{DM: true, Mentions: true}
	})
	// Stop (writes routing backup) and restart -> next run sees routing backup note.
	if err := env.e.BeginResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := env.e.FinishResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	if err := env.e.StartResident(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Back online")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordWarmState(env.e)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentWarmCandidateAccepted(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		realMemory: true,
		cfgMutate: func(c *Config) {
			c.Provider = "anthropic"
			c.Model = "claude-opus-5-5"
			c.CacheRetention = "long"
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:           "Cached resident reply.",
			PrewarmBinding: strings.Repeat("a", 64),
			Usage:          &provider.Usage{Input: 100, Output: 20, TotalTokens: 5120, CacheRead: 5000},
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.PrewarmMinutes = 45
		s.PrewarmDailyLimit = 10
	})
	ans, err := env.e.Respond(ctx, id, "Warm me up")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordWarmState(env.e)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentWarmCandidateRefused(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	env = newGoldenEnv(t, goldenOpts{
		realMemory: true,
		cfgMutate: func(c *Config) {
			c.Provider = "anthropic"
			c.Model = "claude-opus-5-5"
			c.CacheRetention = "long"
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		// Change conversation model during the run so selectionGen advances and warm candidate is refused.
		if err := env.e.SetConversationModel(ctx, resID, "anthropic", "claude-opus-5-6", "low"); err != nil {
			t.Fatal(err)
		}
		return provider.Result{
			Text:           "Model changed mid-run; warm candidate refused.",
			PrewarmBinding: strings.Repeat("b", 64),
			Usage:          &provider.Usage{Input: 100, Output: 20, TotalTokens: 5120, CacheRead: 5000},
		}, nil
	})
	env.e.ResolveModel = func(_ context.Context, sel string) (string, string, error) {
		p, m, _ := strings.Cut(sel, "/")
		return p, m, nil
	}
	env.e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.PrewarmMinutes = 45
		s.PrewarmDailyLimit = 10
	})
	resID = id
	ans, err := env.e.Respond(ctx, id, "Warm candidate should be refused")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordWarmState(env.e)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentHandoffPreparation(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	env = newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		// Append closed exchanges while the model answers so background fold preparation
		// has closed segments to prepare after handOffLocked.
		for i := range 6 {
			if _, err := env.e.Store.AppendBatch(ctx, resID, []store.Message{
				{Role: "user", Text: fmt.Sprintf("prep-seed-%d %s", i, strings.Repeat("q", 2000)), Source: store.Source{Kind: "owner"}},
				{Role: "assistant", Text: "noted", Source: assistantSource},
			}); err != nil {
				t.Fatal(err)
			}
		}
		return provider.Result{
			Text:  "Foreground reply done.",
			Usage: &provider.Usage{Input: 180, Output: 30, TotalTokens: 210},
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.BudgetTokens = 10000
		s.TailTokens = 60
		s.SegmentTokens = 60
		s.FoldTokens = 30
		s.FoldTargetTokens = 30
	})
	resID = id
	ans, err := env.e.Respond(ctx, id, "Trigger background fold preparation")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentGoal(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	env = newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				Text:  "Resident goal step 1.",
				Usage: &provider.Usage{Input: 120, Output: 12, TotalTokens: 132},
			}, nil
		case 2:
			if _, err := env.e.completeGoal(ctx, resID, true); err != nil {
				t.Fatal(err)
			}
			return provider.Result{
				Text:  "Resident goal completed.",
				Usage: &provider.Usage{Input: 160, Output: 12, TotalTokens: 172},
			}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	resID = id
	if _, err := env.e.createGoal(ctx, id, "Resident two-step goal", 0, true); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Pursue goal")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentPromptChangedBetweenRuns(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:  fmt.Sprintf("Reply under prompt v%d.", call),
			Usage: &provider.Usage{Input: 100, Output: 10, TotalTokens: 110},
		}, nil
	})
	id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.Prompt = "Prompt version 1"
	})
	ans1, err1 := env.e.Respond(ctx, id, "First prompt")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#1", ans1, true, err1)

	next := st.Settings
	next.Prompt = "Prompt version 2"
	if err := env.e.Store.UpdateResidentSettings(ctx, id, st.Epoch, st.Settings, next); err != nil {
		t.Fatal(err)
	}
	ans2, err2 := env.e.Respond(ctx, id, "Second prompt")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond#2", ans2, true, err2)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioOrdinaryOverflowToolThenOverflow(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{}, provider.ErrRequestTooLarge
		case 2:
			return provider.Result{
				Text:      "Recovered on step 1; running a tool.",
				ToolCalls: []provider.ToolCall{reviewCell("tc-ovf-1", "1 + 1")},
			}, nil
		case 3:
			return provider.Result{}, provider.ErrRequestTooLarge
		case 4:
			return provider.Result{Text: "Recovered from second-step overflow."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seed := []store.Message{
		{Role: "user", Text: strings.Repeat("old user turn 1 ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant turn 1 ", 20), Source: assistantSource},
		{Role: "user", Text: strings.Repeat("old user turn 2 ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant turn 2 ", 20), Source: assistantSource},
	}
	if _, err := env.e.Store.AppendBatch(ctx, id, seed); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Overflow, tool, then overflow again")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioResidentTurnedOffDuringModelWithGoal(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	var epoch int64
	env = newGoldenEnv(t, goldenOpts{withBoard: true, withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		if call == 1 {
			if err := env.e.BeginResidentStop(ctx, resID, epoch); err != nil {
				t.Fatal(err)
			}
		}
		return provider.Result{
			Text:  "Final answer kept while turning off with goal.",
			Usage: &provider.Usage{Input: 100, Output: 10, TotalTokens: 110},
		}, nil
	})
	id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
	})
	resID, epoch = id, st.Epoch
	if _, err := env.e.createGoal(ctx, id, "Goal interrupted by Resident stop", 0, true); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Turn off during goal step")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}
