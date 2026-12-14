//go:build unix

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("AMQ_TEST_AMQ_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestZapExecsIsolatedCompanionWithArgumentsAndExitUnchanged(t *testing.T) {
	leadingGlobals := [][]string{
		nil,
		{"--no-update-check"},
		{"--no-update-check=true"},
		{"--no-update-check=false", "--no-update-check=true"},
	}
	for _, globals := range leadingGlobals {
		t.Run(fmt.Sprintf("globals_%s", strings.Join(globals, "_")), func(t *testing.T) {
			amq := copyAMQTestBinary(t)
			companion := filepath.Join(filepath.Dir(amq), "amq-zap")
			script := `#!/bin/sh
python3 -c 'import json,sys; print(json.dumps(sys.argv[1:]))' "$@"
printf 'companion diagnostic\n' >&2
exit 23
`
			if err := os.WriteFile(companion, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{"zap", "plan", "--help", "--literal", "--no-update-check"}
			args = append(append([]string{}, globals...), args...)
			cmd := exec.Command(amq, args...)
			cmd.Env = append(os.Environ(), "AMQ_TEST_AMQ_MAIN=1", "AMQ_NO_UPDATE_CHECK=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			runErr := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 23 {
				t.Fatalf("err=%v exit=%v stderr=%q", runErr, exitErr, stderr.String())
			}
			if stderr.String() != "companion diagnostic\n" {
				t.Fatalf("stderr=%q", stderr.String())
			}
			var got []string
			if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &got); err != nil {
				t.Fatalf("stdout=%q: %v", stdout.String(), err)
			}
			want := []string{"plan", "--help", "--literal", "--no-update-check"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("argv=%q want=%q", got, want)
			}
		})
	}
}

func TestZapMissingCompanionInIsolatedDirectory(t *testing.T) {
	amq := copyAMQTestBinary(t)
	cmd := exec.Command(amq, "zap", "status")
	cmd.Env = append(os.Environ(), "AMQ_TEST_AMQ_MAIN=1", "AMQ_NO_UPDATE_CHECK=1", "PATH="+t.TempDir())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 6 {
		t.Fatalf("err=%v exit=%v", err, exitErr)
	}
	want := "COMPANION_MISSING: amq-zap not found next to amq or on PATH; install it with amq (see INSTALL.md)\n"
	if stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}

func copyAMQTestBinary(t *testing.T) string {
	t.Helper()
	source, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "amq-test")
	if err := os.WriteFile(destination, raw, 0o700); err != nil {
		t.Fatal(err)
	}
	return destination
}
