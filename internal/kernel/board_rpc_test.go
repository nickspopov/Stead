package kernel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// board.* calls carry up to 1 MiB of board content plus state through Python RPC; other methods keep MaxHostBytes.
func TestBoardHostCallsUseTheBoardBound(t *testing.T) {
	k := startKernel(t)
	k.SetHandler(func(_ context.Context, method string, arguments json.RawMessage) (json.RawMessage, error) {
		var a struct{ HTML string }
		if err := json.Unmarshal(arguments, &a); err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{"method": method, "html": a.HTML, "state": strings.Repeat("s", 256<<10)})
	})
	result := run(t, k, "r = stead.call('board.write', html='<p>' + 'x' * (1000 * 1024)); (r['method'], len(r['html']), len(r['state']))")
	if result.Error != "" || result.Value != "('board.write', 1024003, 262144)" {
		t.Fatalf("%+v", result.Error+result.Value)
	}
	if result = run(t, k, "stead.call('board.write', html='x' * (1600 * 1024))"); !strings.Contains(result.Error, "arguments exceed size bound") {
		t.Fatal(result.Error)
	}
	if result = run(t, k, "stead.call('other.write', html='x' * (300 * 1024))"); !strings.Contains(result.Error, "arguments exceed size bound") {
		t.Fatal(result.Error)
	}
}
