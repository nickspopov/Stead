package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/nickspopov/stead/internal/voice"
)

const voiceUsage = `Usage: stead voice set-key|remove-key|status [--root PATH | --home PATH]

The OpenAI API key for voice is shared by every agent of a host root; a
standalone home keeps its own. set-key reads the key from stdin (hidden on a
terminal); it is never taken from arguments, environment or config. On macOS it
is stored in the Keychain, elsewhere in <root>/auth with mode 0600.
Without flags the selected agent's host root is used (see stead --help).`

// Replaced in tests.
var (
	voiceConfigured = voice.Configured
	voiceSetKey     = voice.SetKey
	voiceRemoveKey  = voice.RemoveKey
)

func voiceCommand(args []string, out io.Writer) error {
	return runVoice(args, os.Stdin, out, os.Stderr)
}

func runVoice(args []string, stdin io.Reader, out, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintln(out, voiceUsage)
		return nil
	}
	action := args[0]
	flags := flag.NewFlagSet("voice "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "Stead host root")
	home := flags.String("home", "", "agent home; its host root when it has one")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected arguments; set-key reads the key from stdin")
	}
	if *root != "" && *home != "" {
		return errors.New("--root and --home select the same thing; give one")
	}
	target, err := voiceRoot(*root, *home)
	if err != nil {
		return err
	}
	ctx := context.Background()
	switch action {
	case "status":
		configured, err := voiceConfigured(ctx, target)
		if err != nil {
			return err
		}
		state := "not configured (stead voice set-key)"
		if configured {
			state = "configured"
		}
		fmt.Fprintf(out, "Root: %s\nOpenAI voice key: %s\n", target, state)
	case "set-key":
		key, err := readVoiceKey(stdin, stderr)
		if err != nil {
			return err
		}
		if err = voiceSetKey(ctx, target, key); err != nil {
			return err
		}
		fmt.Fprintf(out, "Stored the OpenAI voice key for %s.\n", target)
	case "remove-key":
		if err = voiceRemoveKey(ctx, target); err != nil {
			return err
		}
		fmt.Fprintf(out, "Removed the OpenAI voice key for %s.\n", target)
	default:
		return fmt.Errorf("unknown voice command %q\n%s", action, voiceUsage)
	}
	return nil
}

// voiceRoot is --root, else the host root of the home (--home or the selected
// agent), else the standalone home itself.
func voiceRoot(root, home string) (string, error) {
	if root != "" {
		return filepath.Abs(root)
	}
	if home == "" {
		home = defaultHome()
	}
	home, err := filepath.Abs(home)
	if err != nil {
		return "", err
	}
	if hostRoot, hosted := hostedRoot(home); hosted {
		return hostRoot, nil
	}
	return home, nil
}

// readVoiceKey reads one line from stdin, with echo off on a terminal.
func readVoiceKey(stdin io.Reader, stderr io.Writer) (string, error) {
	if file, ok := stdin.(*os.File); ok && isTerminal(file) {
		if err := stty(stdin, "-echo"); err != nil {
			return "", fmt.Errorf("disable terminal echo: %w", err)
		}
		// Ctrl-C at the prompt skips defers; restore echo before exiting.
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
		finished := make(chan struct{})
		defer func() {
			signal.Stop(interrupt)
			close(finished)
			stty(stdin, "echo")
			fmt.Fprintln(stderr)
		}()
		go func() {
			select {
			case <-interrupt:
				stty(stdin, "echo")
				fmt.Fprintln(stderr)
				os.Exit(130)
			case <-finished:
			}
		}()
		fmt.Fprint(stderr, "OpenAI API key: ")
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", fmt.Errorf("read the OpenAI API key: %w", err)
	}
	return strings.TrimSpace(line), nil
}
