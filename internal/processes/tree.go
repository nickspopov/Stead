package processes

import (
	"context"
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nickspopov/stead/internal/proctable"
)

// listTimeout bounds one SIGTERM or SIGKILL to a tree.
const listTimeout = 2 * time.Second

// tree is a shell with the processes it started, also those in other process
// groups. A process belongs to it by its parent,
// or by the session of the monitor, which is a session of its own: a command
// started after a list was made has no parent left once the shell has ended.
// A process with a new session whose parent has ended does not belong to it.
type tree struct {
	shell int            // 0 once it has been reaped: its ID is no longer its own
	known map[int]string // start times
}

// members lists the tree without the shell. Known processes stay in it when
// their parent ends.
func (t *tree) members(ctx context.Context) ([]int, error) {
	table, err := proctable.List(ctx)
	if err != nil {
		return nil, err
	}
	monitor := os.Getpid()
	belongs := map[int]bool{t.shell: true}
	var queue []int
	if t.shell != 0 {
		queue = []int{t.shell}
	}
	roots := len(queue)
	add := func(pid int) {
		if pid != monitor && !belongs[pid] {
			belongs[pid] = true
			queue = append(queue, pid)
		}
	}
	children := map[int][]int{}
	for pid, process := range table {
		children[process.Parent] = append(children[process.Parent], pid)
		if session, err := unix.Getsid(pid); err == nil && session == monitor || t.known[pid] == process.Start {
			add(pid)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, pid := range children[queue[i]] {
			add(pid)
		}
	}
	t.known = map[int]string{}
	for _, pid := range queue[roots:] {
		t.known[pid] = table[pid].Start
	}
	return queue[roots:], nil
}

func (t *tree) signal(pids []int, sig syscall.Signal) {
	// The shell goes first, or it would start its next command.
	if t.shell != 0 {
		_ = syscall.Kill(-t.shell, sig)
	}
	for _, pid := range pids {
		if group, err := unix.Getpgid(pid); err == nil && group != t.shell {
			_ = syscall.Kill(pid, sig)
		}
	}
}

// terminate and kill reach only the group of the shell when the processes
// cannot be listed.
func (t *tree) terminate() {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	pids, _ := t.members(ctx)
	t.signal(pids, syscall.SIGTERM)
}

func (t *tree) kill() {
	ctx, cancel := context.WithTimeout(context.Background(), listTimeout)
	defer cancel()
	killed := map[int]bool{}
	// A process can fork between the list and its end: look until a list has
	// nothing new.
	for {
		pids, err := t.members(ctx)
		t.signal(pids, syscall.SIGKILL)
		grown := !killed[t.shell]
		killed[t.shell] = true
		for _, pid := range pids {
			grown = grown || !killed[pid]
			killed[pid] = true
		}
		if err != nil || !grown {
			return
		}
	}
}
