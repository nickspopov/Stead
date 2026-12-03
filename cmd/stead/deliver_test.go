package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestDeliverRefusesInvalidUTF8BeforeSending(t *testing.T) {
	var exit exitError
	err := deliverCommand(context.Background(), []string{"--home", t.TempDir(), "--channel", "mail", "--name", "inbox", "--id", "k", "-"}, strings.NewReader("x\xffy"), io.Discard)
	if !errors.As(err, &exit) || exit.code != exitUsage {
		t.Fatalf("err %v", err)
	}
}
