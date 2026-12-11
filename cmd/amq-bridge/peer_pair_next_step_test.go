//go:build unix

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
)

// The printed next step must run as printed: it names --peer,
// --remote-root and --remote-bin, shell-quotes the argv, and `dial set`
// accepts it. A saved-record rerun prints no next step.
func TestPeerPairPrintedNextStepRunsThroughDialSet(t *testing.T) {
	bin := buildBridgeBinary(t)
	// dial set writes under the operator's HOME; keep the scratch HOME.
	// It comes after the binary build so the module cache stays shared.
	t.Setenv("HOME", t.TempDir())
	local := newBridgeRoot(t, "local")
	remote := newBridgeRoot(t, "remote")
	ensureHostID(t, local, "mac")
	ensureHostID(t, remote, "linux")
	localKey := testHostKey("mac", "1")
	remoteKey := testHostKey("linux", "1")
	if err := bridge.WriteIdentity(local, localKey); err != nil {
		t.Fatal(err)
	}
	if err := bridge.WriteIdentity(remote, remoteKey); err != nil {
		t.Fatal(err)
	}
	// An argv element with a space exercises the quoting; the transport
	// itself forwards to the real remote bridge like the other fixtures.
	transportArg := filepath.Join(t.TempDir(), "with space", "fake-transport")
	if err := os.MkdirAll(filepath.Dir(transportArg), 0o700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("#!/bin/sh\nin=$(cat)\nprintf '%%s\\n' \"$in\" | LOCALROOT=%q \"$@\"\n", remote)
	if err := os.WriteFile(transportArg, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	pairOut := capturePairOutput(t, func() error {
		return runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex",
			"--remote-allow-in", "claude", "--remote-root", remote, "--remote-bin", bin, "--", transportArg})
	})
	line, ok := printedNextLine(pairOut)
	if !ok {
		t.Fatalf("pair printed no next step:\n%s", pairOut)
	}
	command := strings.TrimSpace(strings.TrimPrefix(line, "next:"))
	if !strings.Contains(command, "--peer linux") || !strings.Contains(command, "--remote-root") ||
		!strings.Contains(command, "--remote-bin") {
		t.Fatalf("next step is missing required flags: %s", command)
	}
	// Feed the printed line through the real argument parser: split the
	// shell command the way a shell would, strip the leading binary and
	// "dial" tokens, and run dial set.
	parts, splitErr := shellSplit(command)
	if splitErr != nil {
		t.Fatalf("next step is not a valid shell command: %v", splitErr)
	}
	if len(parts) < 3 || parts[1] != "dial" || parts[2] != "set" {
		t.Fatalf("next step is not a dial set line: %s", command)
	}
	if err := runDial(parts[2:]); err != nil {
		t.Fatalf("printed next step does not run: %v\nline: %s", err, command)
	}
	saved, err := bridge.LoadDialConfig(local, "linux")
	if err != nil {
		t.Fatalf("dial set from the printed line saved nothing: %v", err)
	}
	if len(saved.Argv) == 0 || saved.Argv[0] != transportArg || saved.RemoteRoot != remote ||
		saved.RemoteBin != bin {
		t.Fatalf("saved record from the printed line = %+v", saved)
	}
	if saved.Timeout != time.Minute {
		t.Fatalf("saved timeout = %s, want the printed --timeout", saved.Timeout)
	}
	// A rerun with the saved record (no first-time flags) prints nothing.
	rerunOut := capturePairOutput(t, func() error {
		return runPeerPair([]string{"--root", local, "--dial", "linux", "--allow-in", "codex", "--remote-allow-in", "claude"})
	})
	if _, ok := printedNextLine(rerunOut); ok {
		t.Fatalf("saved-record rerun printed a next step:\n%s", rerunOut)
	}
}

func capturePairOutput(t *testing.T, run func() error) string {
	t.Helper()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	stdinReader, stdinWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutReader, stdoutWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stdinWriter.WriteString("y\n"); err != nil {
		t.Fatal(err)
	}
	_ = stdinWriter.Close()
	os.Stdin, os.Stdout = stdinReader, stdoutWriter
	oldTerminal := pairStdinIsTerminal
	pairStdinIsTerminal = func() bool { return true }
	runErr := run()
	pairStdinIsTerminal = oldTerminal
	os.Stdin, os.Stdout = oldStdin, oldStdout
	_ = stdoutWriter.Close()
	var printed bytes.Buffer
	_, _ = printed.ReadFrom(stdoutReader)
	_ = stdinReader.Close()
	_ = stdoutReader.Close()
	if runErr != nil {
		t.Fatalf("peer pair: %v\n%s", runErr, printed.String())
	}
	return printed.String()
}

func printedNextLine(output string) (string, bool) {
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "next:") {
			return line, true
		}
	}
	return "", false
}

// shellSplit splits one POSIX shell command line into words, honoring
// single quotes, double quotes, backslash escapes, and whitespace. Field
// splitting only; no expansions (the printed line has none).
func shellSplit(line string) ([]string, error) {
	var words []string
	var current strings.Builder
	inWord := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case '\'':
			inWord = true
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return nil, errors.New("unterminated single quote")
			}
			current.WriteString(line[i+1 : i+1+end])
			i += end + 1
		case '"':
			inWord = true
			i++
			for i < len(line) && line[i] != '"' {
				if line[i] == '\\' && i+1 < len(line) && strings.ContainsRune("\\$\"`", rune(line[i+1])) {
					i++
				}
				current.WriteByte(line[i])
				i++
			}
			if i >= len(line) {
				return nil, errors.New("unterminated double quote")
			}
		case '\\':
			if i+1 >= len(line) {
				return nil, errors.New("trailing backslash")
			}
			inWord = true
			current.WriteByte(line[i+1])
			i++
		case ' ', '\t', '\n':
			if inWord {
				words = append(words, current.String())
				current.Reset()
				inWord = false
			}
		default:
			inWord = true
			current.WriteByte(c)
		}
	}
	if inWord {
		words = append(words, current.String())
	}
	return words, nil
}
