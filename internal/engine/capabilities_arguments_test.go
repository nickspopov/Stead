package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/processes"
)

func TestInvalidArgumentsNameTheContractWithoutValues(t *testing.T) {
	e := taskEngine(t)
	e.Processes = &processes.Service{} // Argument decoding precedes any shell operation.
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ method, args, want string }{
		{"models.search", `{"limit":"secret-value"}`, "models.search: invalid arguments: argument limit must be an integer in range, not string. Accepted keyword arguments: limit"},
		{"runtime.info", `{"limit":"secret-value"}`, "unknown argument limit"},
		{"shell.start", `{"env":{"N":1}}`, "invalid value in argument env"},
		{"memory.list", `{"dir":5}`, "Accepted keyword arguments: dir"},
		{"models.search", `{"limit":1e999}`, "argument limit must be an integer in range. Accepted"},
		{"models.search", `{"limit":1.5}`, "argument limit must be an integer in range. Accepted"},
		{"runtime.info", `{"stray":"secret-value"}`, `runtime.info: invalid arguments: unknown argument stray. Accepted keyword arguments: none. See stead.describe("runtime.info")`},
		{"jobs.schedule", `{"watch":{"secret-value":1}}`, "jobs.schedule: invalid arguments: an argument has an invalid value. Accepted keyword arguments: "},
	} {
		_, err := e.capability(context.Background(), id, c.method, json.RawMessage(c.args))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "secret-value") || strings.Contains(err.Error(), "1e999") || strings.Contains(err.Error(), "1.5") {
			t.Fatalf("%s %s: %v", c.method, c.args, err)
		}
	}
	if _, err = e.capability(context.Background(), id, "models.search", json.RawMessage(`{"limit":50}`)); err == nil || err.Error() != "model limit must be 1..20" {
		t.Fatalf("runtime error changed: %v", err)
	}
}
