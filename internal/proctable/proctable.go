// Package proctable lists the processes of the machine, to find the descendants
// of one of them.
package proctable

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Process is a listed process. Start tells it from a later one with the same ID.
type Process struct {
	Parent int
	Start  string
}

func List(ctx context.Context) (map[int]Process, error) {
	cmd := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.WaitDelay = 100 * time.Millisecond
	out, err := cmd.Output()
	table := map[int]Process{}
	for line := range strings.Lines(string(out)) {
		var pid, parent int
		if fields := strings.Fields(line); len(fields) == 7 { // lstart has five
			if _, err := fmt.Sscan(line, &pid, &parent); err == nil && pid > 1 {
				table[pid] = Process{parent, strings.Join(fields[2:], " ")}
			}
		}
	}
	return table, err
}
