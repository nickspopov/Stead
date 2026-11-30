package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWebTokenCommand(t *testing.T) {
	home := t.TempDir()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := webCommandIO(args, &out)
		return out.String(), err
	}
	if out, err := run("token", "list", "--home", home); err != nil || out != "No web tokens.\n" {
		t.Fatalf("empty list: %q %v", out, err)
	}
	out, err := run("token", "create", "phone", "--home", home)
	if err != nil || !strings.Contains(out, "steadw_") {
		t.Fatalf("create: %q %v", out, err)
	}
	if _, err := run("token", "create", "--home", home, "phone"); err == nil {
		t.Fatal("duplicate create succeeded")
	}
	if out, err := run("token", "list", "--home", home); err != nil || !strings.HasPrefix(out, "phone\tcreated ") || strings.Contains(out, "steadw_") {
		t.Fatalf("list: %q %v", out, err)
	}
	if _, err := run("token", "revoke", "phone", "--home", home); err != nil {
		t.Fatal(err)
	}
	if _, err := run("token", "revoke", "phone", "--home", home); err == nil {
		t.Fatal("second revoke succeeded")
	}
	root := t.TempDir()
	if _, err := run("token", "create", "host", "--root", root); err != nil {
		t.Fatal(err)
	}
	if out, err := run("token", "list", "--root", root); err != nil || !strings.HasPrefix(out, "host\tcreated ") {
		t.Fatalf("root list: %q %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(root, "web-tokens.json")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"token"}, {"token", "create", "--home", home}, {"token", "list", "extra", "--home", home}, {"login"}} {
		if _, err := run(args...); err == nil || !strings.Contains(err.Error(), "usage") {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
