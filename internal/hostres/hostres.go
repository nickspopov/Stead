// Package hostres samples CPU and memory of the daemon and the processes it
// started with one exec of ps per sample.
package hostres

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

// CacheFor is how long a sample answers repeated requests.
const CacheFor = 2 * time.Second

// Registry names the processes the daemon knows: its own pid, live kernels and
// running shells (whose process group is the shell pid).
type Registry struct {
	DaemonPID int
	// SamplerPID is the ps process of this sample, never a row.
	SamplerPID int
	Kernels    map[int]string // pid -> conversation id
	// KernelsUnknown: a kernel start or eviction held the engine, kernels are not attributed.
	KernelsUnknown bool
	Shells         []Shell
	// Titles names the conversations that own kernels and shells (id -> title).
	Titles map[string]string
}

type Shell struct {
	PID            int
	ID             string
	ConversationID string
	Command        string // the shell's command text; rows carry only CommandName of it
}

// Process is one parsed ps line.
type Process struct {
	PID, PPID, PGID int
	RSSBytes        int64
	CPU             time.Duration // cumulative CPU time
	Elapsed         time.Duration
	Name            string
}

type identity struct {
	start time.Time
	cpu   time.Duration
}

// Sampler keeps the cached sample and the previous CPU times in memory.
type Sampler struct {
	// PS runs ps and returns its output and pid; tests replace it with recorded output.
	PS func(context.Context) (out []byte, pid int, err error)

	mu       sync.Mutex
	cached   localapi.HostResources
	cachedAt time.Time
	previous map[int]identity
	prevAt   time.Time
}

func NewSampler() *Sampler { return &Sampler{PS: runPS} }

// runPS asks for ucomm (the kernel's short name, at most 16 bytes on macOS)
// instead of comm: comm reads every process's executable path and doubles the
// cost of a sample (about 50 ms vs 20 ms with 1500 processes).
func runPS(ctx context.Context) ([]byte, int, error) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil, 0, fmt.Errorf("host sampling is not supported on %s", runtime.GOOS)
	}
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "/bin/ps", "-axo", "pid=,ppid=,pgid=,rss=,time=,etime=,ucomm=")
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return nil, 0, err
	}
	err := cmd.Wait()
	return out.Bytes(), cmd.Process.Pid, err
}

// Sample returns the cached sample when it is younger than CacheFor, else
// execs ps once; registry is called only then. took is the duration of a
// fresh sample and zero for a cached one.
func (s *Sampler) Sample(ctx context.Context, registry func(context.Context) (Registry, error)) (result localapi.HostResources, took time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if !s.cachedAt.IsZero() && now.Sub(s.cachedAt) < CacheFor {
		return s.cached, 0
	}
	reg, err := registry(ctx)
	if err != nil {
		return unavailable(now, "process registry: "+err.Error()), time.Since(now)
	}
	out, pid, err := s.PS(ctx)
	if err != nil {
		return unavailable(now, "ps: "+err.Error()), time.Since(now)
	}
	sampled := time.Now()
	processes, unparsed := Parse(out)
	reg.SamplerPID = pid
	result, current := Aggregate(processes, reg, sampled, s.previous, s.prevAt)
	var reasons []string
	if result.Reason != "" {
		reasons = append(reasons, result.Reason)
	}
	if unparsed > 0 {
		reasons = append(reasons, fmt.Sprintf("%d ps lines could not be parsed", unparsed))
	}
	if reg.KernelsUnknown {
		reasons = append(reasons, "kernels are not attributed while one starts or stops")
	}
	if len(reasons) > 0 {
		result.Status, result.Reason = localapi.HostStatusPartial, strings.Join(reasons, "; ")
	}
	s.previous, s.prevAt = current, sampled
	s.cached, s.cachedAt = result, sampled
	return result, time.Since(now)
}

func unavailable(now time.Time, reason string) localapi.HostResources {
	if len(reason) > 200 {
		reason = reason[:200]
	}
	return localapi.HostResources{SampledAt: now.UTC(), Status: localapi.HostStatusUnavailable, Reason: reason, Rows: []localapi.HostProcess{}}
}

// Parse reads "pid ppid pgid rss time etime ucomm" lines; ucomm is last and
// may contain spaces. It returns the parsed processes and the count of bad lines.
func Parse(out []byte) ([]Process, int) {
	var processes []Process
	unparsed := 0
	for _, line := range bytes.Split(out, []byte("\n")) {
		fields := strings.Fields(string(line))
		if len(fields) == 0 {
			continue
		}
		p, ok := parseLine(fields)
		if !ok {
			unparsed++
			continue
		}
		processes = append(processes, p)
	}
	return processes, unparsed
}

func parseLine(fields []string) (Process, bool) {
	if len(fields) < 7 {
		return Process{}, false
	}
	var ints [4]int64
	for i := range ints {
		n, err := strconv.ParseInt(fields[i], 10, 64)
		if err != nil {
			return Process{}, false
		}
		ints[i] = n
	}
	cpu, ok := parseClock(fields[4])
	if !ok {
		return Process{}, false
	}
	elapsed, ok := parseClock(fields[5])
	if !ok {
		return Process{}, false
	}
	return Process{PID: int(ints[0]), PPID: int(ints[1]), PGID: int(ints[2]), RSSBytes: ints[3] * 1024,
		CPU: cpu, Elapsed: elapsed, Name: filepath.Base(strings.Join(fields[6:], " "))}, true
}

// parseClock reads ps time/etime: [[dd-]hh:]mm:ss[.ff].
func parseClock(text string) (time.Duration, bool) {
	var days int64
	if d, rest, found := strings.Cut(text, "-"); found {
		n, err := strconv.ParseInt(d, 10, 64)
		if err != nil {
			return 0, false
		}
		days, text = n, rest
	}
	parts := strings.Split(text, ":")
	if len(parts) < 2 || len(parts) > 3 {
		return 0, false
	}
	seconds, err := strconv.ParseFloat(parts[len(parts)-1], 64)
	if err != nil {
		return 0, false
	}
	total := time.Duration(seconds * float64(time.Second))
	unit := time.Minute
	for i := len(parts) - 2; i >= 0; i-- {
		n, err := strconv.ParseInt(parts[i], 10, 64)
		if err != nil {
			return 0, false
		}
		total += time.Duration(n) * unit
		unit *= 60
	}
	return total + time.Duration(days)*24*time.Hour, true
}

// Aggregate selects the daemon, its descendants and every process in a
// registered shell's group, and computes CPU against the previous sample.
// Identity across samples is pid plus start time (±1 s), so a reused pid
// never yields a delta. It returns the result and the CPU times to keep.
func Aggregate(processes []Process, reg Registry, now time.Time, previous map[int]identity, prevAt time.Time) (localapi.HostResources, map[int]identity) {
	children := map[int][]int{}
	byPID := map[int]Process{}
	for _, p := range processes {
		byPID[p.PID] = p
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	shellByPGID := map[int]Shell{}
	for _, sh := range reg.Shells {
		shellByPGID[sh.PID] = sh
	}
	selected := map[int]bool{}
	var walk func(int)
	walk = func(pid int) {
		if selected[pid] || pid == reg.SamplerPID {
			return
		}
		if _, ok := byPID[pid]; !ok {
			return
		}
		selected[pid] = true
		for _, child := range children[pid] {
			walk(child)
		}
	}
	walk(reg.DaemonPID)
	for _, p := range processes {
		if _, ok := shellByPGID[p.PGID]; ok {
			walk(p.PID)
		}
	}

	result := localapi.HostResources{SampledAt: now.UTC(), Status: localapi.HostStatusOK, Rows: []localapi.HostProcess{}}
	current := make(map[int]identity, len(selected))
	wall := now.Sub(prevAt)
	var total float64
	measured := false
	for pid := range selected {
		p := byPID[pid]
		start := now.Add(-p.Elapsed).Round(time.Second)
		current[pid] = identity{start: start, cpu: p.CPU}
		row := localapi.HostProcess{PID: pid, PPID: p.PPID, Role: localapi.HostRoleOther, Name: p.Name, RSSBytes: p.RSSBytes, StartedAt: start.UTC()}
		if prev, ok := previous[pid]; ok && !prevAt.IsZero() && wall > 0 && absDuration(prev.start.Sub(start)) <= time.Second && p.CPU >= prev.cpu {
			cpu := float64(p.CPU-prev.cpu) / float64(wall) * 100
			row.CPUPercent = &cpu
			total += cpu
			measured = true
		}
		switch conversation, kernel := reg.Kernels[pid]; {
		case pid == reg.DaemonPID:
			row.Role = localapi.HostRoleDaemon
		case kernel:
			row.Role, row.ConversationID = localapi.HostRoleKernel, conversation
			result.Kernels++
		case shellByPGID[p.PGID].ID != "":
			sh := shellByPGID[p.PGID]
			row.Role, row.ShellID, row.ConversationID, row.Command = localapi.HostRoleShell, sh.ID, sh.ConversationID, ShellLabel(sh.Command, p.Name)
		case p.Name == "node" || p.Name == "claude":
			row.Role = localapi.HostRoleProvider
		}
		if row.ConversationID != "" {
			row.ProfileID, row.ConversationTitle = localapi.DefaultProfile, reg.Titles[row.ConversationID]
		}
		result.RSSBytes += p.RSSBytes
		result.Rows = append(result.Rows, row)
	}
	if measured {
		result.CPUPercent = &total
	}
	vanished := 0
	for pid := range reg.Kernels {
		if !selected[pid] {
			vanished++
		}
	}
	groups := map[int]bool{}
	for _, p := range processes {
		groups[p.PGID] = true
	}
	for pgid := range shellByPGID {
		if !groups[pgid] {
			vanished++
		}
	}
	if vanished > 0 {
		result.Status, result.Reason = localapi.HostStatusPartial, fmt.Sprintf("%d registered processes exited during sampling", vanished)
	}
	result.Processes = len(result.Rows)
	sort.Slice(result.Rows, func(i, j int) bool {
		a, b := result.Rows[i], result.Rows[j]
		if a.RSSBytes != b.RSSBytes {
			return a.RSSBytes > b.RSSBytes
		}
		return a.PID < b.PID
	})
	if len(result.Rows) > localapi.MaxHostRows {
		result.Rows, result.Truncated = result.Rows[:localapi.MaxHostRows], true
	}
	return result, current
}

// CommandName labels a shell command from a fixed table only: the first
// program after VAR=value assignments, wrappers (env, exec, time) and setup
// statements (export, cd, if, for, …) when that program is a known one, plus
// its subcommand when the next word is one of the program's known
// subcommands ("go test", "npm run"). A program named by "$VAR" resolves to
// the base name of a path assigned earlier ("$GO" -> go). Any other program
// gives "", so no script name, argument or value from the command ever shows.
func CommandName(command string) string {
	paths := map[string]string{}
	for _, words := range shellWords(command) {
		for len(words) > 0 && (words[0].assignment() || wrappers[words[0].text]) {
			if name, value, _ := strings.Cut(words[0].text, "="); words[0].assignment() && strings.Contains(value, "/") {
				paths[name] = value
			}
			words = words[1:]
		}
		if len(words) == 0 || statements[words[0].text] {
			continue
		}
		program := words[0].text
		if variable, ok := strings.CutPrefix(strings.Trim(program, "{}"), "$"); ok {
			program = paths[strings.Trim(variable, "{}")]
		} else if words[0].quoted {
			return ""
		}
		program = filepath.Base(program)
		subs, known := programs[program]
		if !known {
			return ""
		}
		if len(words) > 1 && !words[1].quoted && slices.Contains(subs, words[1].text) {
			return program + " " + words[1].text
		}
		return program
	}
	return ""
}

// ShellLabel is a shell row's label: CommandName of its command, else the
// process name when that is a known program, else "command".
func ShellLabel(command, process string) string {
	if label := CommandName(command); label != "" {
		return label
	}
	if _, known := programs[process]; known {
		return process
	}
	return "command"
}

var (
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	wrappers   = map[string]bool{"env": true, "exec": true, "time": true, "nohup": true, "then": true, "do": true, "else": true, "!": true}
	statements = map[string]bool{"export": true, "cd": true, "pushd": true, "source": true, ".": true, "set": true, "unset": true, "if": true, "for": true, "while": true, "until": true, "case": true, "local": true, "declare": true, "alias": true, "fi": true, "done": true, "esac": true}
	// programs are the only labels a shell row can show, each with the
	// subcommands that may follow it.
	programs = map[string][]string{
		"go":            {"test", "build", "vet", "run", "generate", "mod", "tool"},
		"node":          nil,
		"npm":           {"run", "test", "ci", "install", "exec"},
		"npx":           {"vitest", "tsc", "vite", "playwright"},
		"python":        nil,
		"python3":       nil,
		"python3.13":    nil,
		"uv":            {"run", "sync", "pip"},
		"git":           {"status", "diff", "log", "show", "fetch", "pull", "push", "commit", "add", "worktree", "clone", "checkout", "rebase", "merge"},
		"docker":        {"build", "run", "compose", "ps", "logs"},
		"make":          nil,
		"cargo":         {"build", "test", "run", "check"},
		"bash":          nil,
		"sh":            nil,
		"zsh":           nil,
		"curl":          nil,
		"sqlite3":       nil,
		"rg":            nil,
		"stead":         {"host", "run", "status", "web", "service"},
		"Google Chrome": nil,
		"chrome":        nil,
		"sleep":         nil,
		"gofmt":         nil,
		"swift":         {"build", "test", "run"},
	}
)

type word struct {
	text   string // quotes removed
	quoted bool
}

func (w word) assignment() bool { return assignment.MatchString(w.text) }

// shellWords splits a command into simple commands (at ; & | ( ) and newlines)
// of words, honouring single and double quotes; it is a labeller, not a parser.
func shellWords(command string) [][]word {
	var out [][]word
	var current []word
	var text strings.Builder
	quoted, inWord := false, false
	var quote rune
	endWord := func() {
		if inWord {
			current = append(current, word{text: text.String(), quoted: quoted})
		}
		text.Reset()
		quoted, inWord = false, false
	}
	endCommand := func() {
		endWord()
		if len(current) > 0 {
			out = append(out, current)
		}
		current = nil
	}
	for _, r := range command {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			text.WriteRune(r)
		case r == '"' || r == '\'':
			quote, quoted, inWord = r, true, true
		case strings.ContainsRune(";&|()\n", r):
			endCommand()
		case r == ' ' || r == '\t':
			endWord()
		default:
			text.WriteRune(r)
			inWord = true
		}
	}
	endCommand()
	return out
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
