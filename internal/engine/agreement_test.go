package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func agreementCall(e *Engine, id, method, path string) error {
	call := map[string]string{"path": path}
	switch method {
	case "memory.write":
		readBeforeWrite(e, id, path)
		call["content"] = "# Agreement\n\nSYNTHETIC\n"
	case "memory.edit":
		call["old_str"], call["new_str"] = "SYNTHETIC", "SYNTHETIC EDIT"
	case "memory.append":
		call["text"] = "SYNTHETIC LINE"
	}
	args, _ := json.Marshal(call)
	_, err := e.capability(context.Background(), id, method, args)
	return err
}

func agreementResident(t *testing.T, e *Engine, attached bool) string {
	t.Helper()
	settings := store.DefaultResidentSettings()
	settings.Agreement = attached
	if err := e.Store.CreateResidentWithState(context.Background(), "resident-1", "test/resident", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}
	return "resident-1"
}

func agreementChild(t *testing.T, e *Engine, parent, name, mode string) string {
	t.Helper()
	child, err := e.Tasks.SpawnWithOptions(context.Background(), parent, name, "synthetic brief", tasks.AgentOptions{Memory: mode})
	if err != nil {
		t.Fatal(err)
	}
	return child.ID
}

func TestAgreementUnattachedIsOrdinaryMemory(t *testing.T) {
	for _, withResident := range []bool{false, true} {
		e, _, root := memoryModeEngine(t)
		if err := agreementCall(e, root, "memory.write", "AGREEMENT.md"); err != nil {
			t.Fatal(err)
		}
		if withResident {
			agreementResident(t, e, false)
		}
		if got, err := e.Memory.Read(context.Background(), "AGREEMENT.md"); err != nil || !strings.Contains(got, "SYNTHETIC") {
			t.Fatalf("existing file changed: %q %v", got, err)
		}
		child := agreementChild(t, e, root, "reflection-1", "full")
		for _, call := range [][2]string{{root, "memory.write"}, {child, "memory.write"}, {child, "memory.delete"}} {
			if err := agreementCall(e, call[0], call[1], "AGREEMENT.md"); err != nil {
				t.Fatalf("resident=%v %s by %s: %v", withResident, call[1], call[0], err)
			}
		}
	}
}

func TestAgreementAttachedOnlyActiveResidentEdits(t *testing.T) {
	ctx := context.Background()
	e, _, root := memoryModeEngine(t)
	resident := agreementResident(t, e, true)
	for _, method := range []string{"memory.write", "memory.edit", "memory.append"} {
		if err := agreementCall(e, resident, method, "AGREEMENT.md"); err != nil {
			t.Fatal(method, err)
		}
	}
	callers := map[string]string{
		"ordinary root":         root,
		"child of root":         agreementChild(t, e, root, "worker", "full"),
		"reflector of root":     agreementChild(t, e, root, "reflection-1", "full"),
		"reflector of Resident": agreementChild(t, e, resident, "reflection-2", "full"),
		"child of Resident":     agreementChild(t, e, resident, "worker", "full"),
	}
	before, err := e.Memory.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, id := range callers {
		for _, method := range memoryMutations {
			for _, path := range []string{"AGREEMENT.md", "agreement.md", "Agreement.MD"} {
				if err := agreementCall(e, id, method, path); err == nil || !strings.Contains(err.Error(), "only by the active Resident") {
					t.Errorf("%s %s %s: %v", name, method, path, err)
				}
			}
		}
	}
	none := agreementChild(t, e, resident, "coder", "none")
	if err := agreementCall(e, none, "memory.write", "AGREEMENT.md"); err == nil || !strings.Contains(err.Error(), "memory none") {
		t.Errorf("memory none child: %v", err)
	}
	if got, err := e.Memory.Read(ctx, "AGREEMENT.md"); err != nil || !strings.Contains(got, "SYNTHETIC") {
		t.Fatalf("refused calls changed the Agreement: %q %v", got, err)
	}
	if after, err := e.Memory.Snapshot(ctx); err != nil || after.Revision != before.Revision {
		t.Fatalf("refused calls changed memory: %s -> %s %v", before.Revision, after.Revision, err)
	}
	for name, id := range callers {
		if err := agreementCall(e, id, "memory.write", "notes/AGREEMENT.md"); err != nil {
			t.Errorf("%s nested write: %v", name, err)
		}
	}
	for _, method := range memoryMutations {
		if err := agreementCall(e, resident, method, "agreement.md"); err == nil || !strings.Contains(err.Error(), "exactly AGREEMENT.md") {
			t.Errorf("Resident %s case variant: %v", method, err)
		}
	}
	if err := agreementCall(e, resident, "memory.delete", "AGREEMENT.md"); err != nil {
		t.Fatal(err)
	}
	if err := agreementCall(e, resident, "memory.write", "AGREEMENT.md"); err != nil {
		t.Fatal(err)
	}
	for _, to := range []string{store.ResidentStopping, store.ResidentOff} {
		from := map[string]string{store.ResidentStopping: store.ResidentOn, store.ResidentOff: store.ResidentStopping}[to]
		if err := e.Store.TransitionResident(ctx, resident, 1, from, to); err != nil {
			t.Fatal(err)
		}
		for _, method := range memoryMutations {
			if err := agreementCall(e, resident, method, "AGREEMENT.md"); err == nil || !strings.Contains(err.Error(), "only by the active Resident") {
				t.Errorf("Resident %s %s: %v", to, method, err)
			}
		}
	}
}
