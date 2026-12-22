package kernel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

// reopen saves k, sends the checkpoint through its stored form and restores it
// into a fresh kernel.
func reopen(t *testing.T, k *Kernel) (*Kernel, Checkpoint) {
	t.Helper()
	checkpoint, err := k.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stored, err := EncodeCheckpoint(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	var reopened Checkpoint
	if err = json.Unmarshal(stored, &reopened); err != nil {
		t.Fatal(err)
	}
	fresh := startKernel(t)
	unbound, err := fresh.Restore(context.Background(), reopened)
	if err != nil || len(unbound) != 0 {
		t.Fatalf("restore: unbound %v, %v", unbound, err)
	}
	return fresh, checkpoint
}

func mustRun(t *testing.T, k *Kernel, code string) {
	t.Helper()
	if result := run(t, k, code); result.Error != "" {
		t.Fatal(result.Error)
	}
}

func TestCheckpointBindsStandardLibraryNamesAgain(t *testing.T) {
	k := startKernel(t)
	mustRun(t, k, `import json, re, datetime as dt, os.path as osp, urllib.request, collections.abc
import xml.etree.ElementTree as ET
from pathlib import Path, PurePosixPath, PureWindowsPath
from collections import Counter, defaultdict
from datetime import datetime
from concurrent.futures import ThreadPoolExecutor
from urllib.parse import quote as escape
from os import getcwd
from time import sleep
show = print
root = Path('/srv/data') / 'réports'
relative = Path('notes/today.md')
pure = PurePosixPath('/a/../b')
windows = PureWindowsPath('C:/x')
undecodable = Path(b'/tmp/\xff'.decode('utf-8', 'surrogateescape'))`)
	fresh, checkpoint := reopen(t, k)
	if len(checkpoint.Bindings) != 23 {
		t.Fatalf("bindings %v omitted %v", checkpoint.Bindings, checkpoint.Omitted)
	}
	mustRun(t, fresh, `restored = dict(globals())
import json as j, re as r, datetime as d, posixpath, sys, collections, pathlib, concurrent.futures, os, time, builtins
assert json is j and re is r and dt is d and osp is posixpath
assert urllib.request.Request and urllib.parse.quote and collections.abc.Mapping
assert ET is sys.modules['xml.etree.ElementTree'] and ET.fromstring('<a/>').tag == 'a'
assert Path is pathlib.Path and PurePosixPath is pathlib.PurePosixPath and PureWindowsPath is pathlib.PureWindowsPath
assert Counter is collections.Counter and defaultdict is collections.defaultdict and datetime is d.datetime
assert ThreadPoolExecutor is concurrent.futures.ThreadPoolExecutor and escape is urllib.parse.quote
assert getcwd is os.getcwd and sleep is time.sleep and show is builtins.print
assert type(root) is pathlib.PosixPath and str(root) == '/srv/data/réports'
assert relative == Path('notes/today.md') and not relative.is_absolute()
assert type(pure) is PurePosixPath and str(pure) == '/a/../b'
assert type(windows) is PureWindowsPath and str(windows) == 'C:\\x'
assert os.fsencode(undecodable) == b'/tmp/\xff'`)
}

// A name that would come back as something else must be reported as lost.
func TestCheckpointOmitsNearMatches(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "colorsys.py"), []byte("def rgb_to_hsv(*a): return 'local'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for name, code := range map[string]string{
		"local module":             fmt.Sprintf("import sys; sys.path.insert(0, %q); sys.modules.pop('colorsys', None)\nimport colorsys as lost", directory),
		"local object":             fmt.Sprintf("import sys; sys.path.insert(0, %q); sys.modules.pop('colorsys', None)\nfrom colorsys import rgb_to_hsv as lost", directory),
		"injected module":          "import sys, types; sys.modules['wave'] = lost = types.ModuleType('wave')",
		"injected child":           "import sys, types, xml; sys.modules['xml.extra'] = types.ModuleType('xml.extra'); lost = xml",
		"replaced function":        "import time, functools\n@functools.wraps(time.sleep)\ndef lost(s): pass\ntime.sleep = lost",
		"replaced python function": "import textwrap, functools\n@functools.wraps(textwrap.dedent)\ndef lost(s): pass\ntextwrap.dedent = lost",
		"replaced class":           "import datetime\nclass lost(datetime.datetime): pass\ndatetime.datetime = lost",
		"stale module":             "import sys, colorsys as lost; del sys.modules['colorsys']; import colorsys",
		"program module":           "import sqlite3.__main__ as lost",
		"stale function":           "import json, importlib\nfrom json import dumps as lost\nimportlib.reload(json)",
		"user function":            "def lost(): pass",
		"path subclass":            "import pathlib\nclass P(pathlib.PosixPath): pass\nlost = P('/a')",
		"path in a list":           "import pathlib\nlost = [pathlib.Path('/a')]",
		"library instance":         "import re\nlost = re.compile('a')",
		"bound method":             "lost = [].append",
		"partial":                  "import functools\nlost = functools.partial(print, 1)",
		"future feature":           "from __future__ import annotations as lost",
	} {
		t.Run(name, func(t *testing.T) {
			k := startKernel(t)
			mustRun(t, k, code+"\nkept = 1")
			fresh, checkpoint := reopen(t, k)
			if checkpoint.Bindings["lost"] != nil || !slices.Contains(checkpoint.Omitted, "lost") {
				t.Fatalf("near match saved: %s", checkpoint.Bindings["lost"])
			}
			mustRun(t, fresh, "assert kept == 1 and 'lost' not in globals()")
		})
	}
}

func TestCheckpointBindingsRunNoUserHooks(t *testing.T) {
	k := startKernel(t)
	mustRun(t, k, `class Meta(type):
    def __getattribute__(cls, name): raise AssertionError('hook')
class Hooked(metaclass=Meta): pass
class Lying:
    @property
    def __class__(self): raise AssertionError('hook')
    def __getattr__(self, name): raise AssertionError('hook')
lying = Lying()
class Equal(type):
    def __eq__(cls, other): raise RuntimeError('hook')
    def __hash__(cls): raise RuntimeError('hook')
class Compared(metaclass=Equal): pass
compared = Compared()
import pathlib
unset = pathlib.PosixPath.__new__(pathlib.PosixPath)
space = {'__builtins__': __builtins__}
exec('class bare: pass', space)
bare = space['bare']
del space`)
	checkpoint, err := k.Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Meta", "Hooked", "Lying", "lying", "Equal", "Compared", "compared", "unset", "bare"} {
		if !slices.Contains(checkpoint.Omitted, name) {
			t.Fatalf("%s not omitted: %+v", name, checkpoint)
		}
	}
}

// Another Python version or a newer Stead may have written the checkpoint.
func TestRestoreReportsWhatItCannotBind(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, "ran")
	bindings := map[string]json.RawMessage{
		"json":      json.RawMessage(`{"module":"json","submodules":["json.decoder"]}`),
		"gone":      json.RawMessage(`{"module":"json","name":"no_such_name"}`),
		"removed":   json.RawMessage(`{"module":"json","submodules":["json.no_such_module"]}`),
		"foreign":   json.RawMessage(`{"module":"stead_client.skill_loader"}`),
		"newer":     json.RawMessage(`{"source":"open('` + marker + `','w')"}`),
		"malformed": json.RawMessage(`[1]`),
		"instance":  json.RawMessage(`{"module":"os","name":"environ"}`),
		"method":    json.RawMessage(`{"module":"random","name":"choice"}`),
		"alias":     json.RawMessage(`{"module":"multiprocessing","name":"Pool"}`),
		"program":   json.RawMessage(`{"module":"unittest.__main__"}`),
		"badpath":   json.RawMessage(`{"path":"/a","type":"Path"}`),
	}
	k := startKernel(t)
	unbound, err := k.Restore(context.Background(), Checkpoint{Version: 1, Variables: map[string]json.RawMessage{"x": json.RawMessage("1")}, Bindings: bindings, Omitted: []string{}})
	slices.Sort(unbound)
	if err != nil || !slices.Equal(unbound, []string{"alias", "badpath", "foreign", "gone", "instance", "malformed", "method", "newer", "program", "removed"}) {
		t.Fatalf("unbound %v, %v", unbound, err)
	}
	mustRun(t, k, "assert x == 1 and json.loads('2') == 2\nassert not {'gone', 'removed', 'foreign', 'newer', 'malformed', 'badpath', 'instance', 'method', 'alias', 'program'} & set(globals())\nimport sys\nassert 'unittest' not in sys.modules")
	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("saved source ran: %v", err)
	}

	for _, name := range []string{"stead", "__builtins__", "x"} {
		k = startKernel(t)
		bad := Checkpoint{Version: 1, Variables: map[string]json.RawMessage{"x": json.RawMessage("1")}, Bindings: map[string]json.RawMessage{name: bindings["json"]}, Omitted: []string{}}
		if _, err = k.Restore(context.Background(), bad); err == nil {
			t.Fatalf("binding %q accepted", name)
		}
		mustRun(t, k, "assert 'x' not in globals()")
	}
}

// A patched attribute of another module must not decide what comes back.
func TestCheckpointBindsTheDefiningModule(t *testing.T) {
	k := startKernel(t)
	mustRun(t, k, "import multiprocessing, multiprocessing.pool, re\nmultiprocessing.Pool = pool = multiprocessing.pool.Pool\nre.compile = inner = re._compiler.compile")
	fresh, _ := reopen(t, k)
	mustRun(t, fresh, "import multiprocessing.pool, re\nassert pool is multiprocessing.pool.Pool and inner is re._compiler.compile and re.compile is not inner")
}

// An installed package under the name of a missing standard module must not run.
func TestRestoreImportsOnlyTheStandardLibrary(t *testing.T) {
	directory := t.TempDir()
	marker := filepath.Join(directory, "ran")
	if err := os.WriteFile(filepath.Join(directory, "colorsys.py"), []byte("open("+strconv.Quote(marker)+", 'w').close()\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../python/stead_repl.py")
	if err != nil {
		t.Fatal(err)
	}
	code := fmt.Sprintf(`import sys
sys.path.insert(0, %q)
import importlib.util
spec = importlib.util.spec_from_file_location('repl', %[2]q)
repl = importlib.util.module_from_spec(spec)
spec.loader.exec_module(repl)
sys.modules.pop('colorsys', None)
before = sys.path[:], sys.meta_path[:]
with repl.only_stdlib_imports():
    module = repl.resolve({'module': 'colorsys'})
assert module.__file__.startswith(repl.STDLIB) and before == (sys.path, sys.meta_path)`, directory, script)
	mustRun(t, startKernel(t), code)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("a substitute module ran: %v", err)
	}
}
