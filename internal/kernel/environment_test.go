package kernel

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostPathPreservesPrecedenceAndFillsDefaults(t *testing.T) {
	for _, test := range []struct {
		name      string
		inherited string
		home      string
		want      string
	}{
		{
			name:      "explicit paths precede deduplicated defaults",
			inherited: "/custom/bin:/usr/bin:/bin:/custom/bin:/opt/homebrew/bin",
			home:      "/owner",
			want:      "/custom/bin:/usr/bin:/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/local/sbin:/owner/.local/bin:/usr/sbin:/sbin",
		},
		{
			name: "absent path and home",
			want: "/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/local/sbin:/usr/bin:/bin:/usr/sbin:/sbin",
		},
		{
			name:      "explicit current directory remains explicit",
			inherited: ":/bin:",
			home:      "/owner",
			want:      ":/bin:/opt/homebrew/bin:/opt/homebrew/sbin:/usr/local/bin:/usr/local/sbin:/owner/.local/bin:/usr/bin:/usr/sbin:/sbin",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := hostPath(test.inherited, test.home); got != test.want {
				t.Fatalf("PATH = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMinimalLaunchdPathRunsHostCommand(t *testing.T) {
	// Resolve Python before replacing PATH with launchd's minimal environment.
	t.Setenv("STEAD_TEST_PYTHON", pythonPath(t))
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0700); err != nil {
		t.Fatal(err)
	}
	command := filepath.Join(bin, "stead-test-host-command")
	if err := os.WriteFile(command, []byte("#!/bin/sh\nprintf 'host-command-ok\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	k := startKernel(t)
	result := run(t, k, fmt.Sprintf(`import os, shutil, subprocess
assert os.environ['HOME'] == %q
assert os.getcwd() == %q
assert os.environ['PATH'].startswith('/usr/bin:/bin:')
assert len(os.environ['PATH'].split(':')) == len(set(os.environ['PATH'].split(':')))
assert '/opt/homebrew/bin' in os.environ['PATH'].split(':')
assert '/opt/homebrew/sbin' in os.environ['PATH'].split(':')
assert '/usr/local/bin' in os.environ['PATH'].split(':')
assert shutil.which('stead-test-host-command') == %q
child = subprocess.run(['stead-test-host-command'], check=True, capture_output=True, text=True)
child.stdout`, home, cwd, command))
	if result.Error != "" || strings.Trim(result.Value, "'\"") != `host-command-ok\n` {
		t.Fatalf("%+v", result)
	}
}
