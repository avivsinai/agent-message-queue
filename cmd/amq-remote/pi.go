package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/integrations/pi"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

const piUsage = "Usage: amq-remote pi bridge-path | prompt-hook (--probe|--send) --root ROOT --session ID --target TARGET --generation ID"

// piSubcommand hands out the pi extension built into this binary. A pi host
// loads the file it prints, so the bridge always matches the amq-remote on
// the machine.
func piSubcommand(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "prompt-hook" {
		return piPromptHook(args[1:], stdin, stdout)
	}
	if len(args) != 1 || args[0] != "bridge-path" {
		say(stderr, "%s", piUsage)
		return protocol.ExitUsage
	}
	home, err := amqhome.EnsureDir()
	if err != nil {
		say(stderr, "pi bridge-path: %v", err)
		return 1
	}
	path, err := writePiBridge(home)
	if err != nil {
		say(stderr, "pi bridge-path: %v", err)
		return 1
	}
	say(stdout, "%s", path)
	return 0
}

// piPromptHook is fail-open: observed TUI input has already continued to the
// agent when this observer runs. Only its routing facts are in argv; words
// stay on the private stdin pipe.
func piPromptHook(args []string, stdin io.Reader, stdout io.Writer) int {
	defer func() { _ = recover() }()
	fs := flag.NewFlagSet("pi prompt-hook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "AMQ root")
	session := fs.String("session", "", "pi native session")
	target := fs.String("target", "", "exact originating pi target")
	generation := fs.String("generation", "", "originating bridge generation")
	probe := fs.Bool("probe", false, "metadata-only capture consent probe")
	send := fs.Bool("send", false, "send words after bridge-held consent")
	if fs.Parse(args) != nil || *root == "" || *session == "" || *target == "" || *generation == "" || fs.NArg() != 0 || *probe == *send {
		return 0
	}
	if *probe {
		status := ReportPiPrompt(*root, *session, *target, *generation, "", time.Now().Add(promptHookBudget))
		if status == "consented" {
			_, _ = io.WriteString(stdout, "consented\n")
		} else {
			_, _ = io.WriteString(stdout, "refused\n")
		}
		return 0
	}
	deadline := time.Now().Add(promptHookBudget)
	capture, err := OpenPiPromptCapture(*root, *session, *target, *generation, deadline)
	if err != nil {
		_, _ = io.WriteString(stdout, "refused\n")
		return 0
	}
	// The helper's own exact-binding consent is established before the first
	// stdin read. A refusal or rebind teardown never consumes owner words.
	words, err := io.ReadAll(io.LimitReader(stdin, instruction.MaxPromptBytes+1))
	if err != nil || len(words) > instruction.MaxPromptBytes {
		_ = capture.Close()
		_, _ = io.WriteString(stdout, "refused\n")
		return 0
	}
	status := SendPiPrompt(*root, *session, *target, *generation, string(words), capture, deadline)
	if status == "" {
		status = "unknown"
	}
	_, _ = io.WriteString(stdout, status+"\n")
	return 0
}

// writePiBridge writes the built-in extension to <amqHome>/pi/amq-bridge.ts
// when the file there differs, and returns its path. pi reads the file once
// at start, so a replace under a running pi changes nothing until it restarts.
func writePiBridge(amqHome string) (string, error) {
	dir := filepath.Join(amqHome, "pi")
	path := filepath.Join(dir, "amq-bridge.ts")
	// pi runs this file as code: write it only into a plain directory.
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	if info, err := os.Lstat(dir); err != nil {
		return "", err
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%s is not a plain directory", dir)
	}
	if _, err := fsq.WriteStateFile(amqHome, filepath.Join("pi", "amq-bridge.ts"), pibridge.Source, 0o600); err != nil {
		return "", err
	}
	helper, _, err := stableExecutable()
	if err != nil {
		return "", err
	}
	if err := writePiHelper(filepath.Join(dir, "amq-remote"), helper); err != nil {
		return "", err
	}
	return path, nil
}

// writePiHelper pins the extension to the stable amq-remote executable that
// supplied it. The sidecar is a copy, never a symlink or a PATH lookup.
func writePiHelper(path, stable string) error {
	source, err := os.Open(stable)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	info, err := source.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("stable amq-remote is not a regular file")
	}
	_, err = fsq.WriteStateFileStream(filepath.Dir(filepath.Dir(path)), filepath.Join("pi", "amq-remote"), 0o700, func(w io.Writer) error {
		_, err := io.Copy(w, source)
		return err
	})
	return err
}
