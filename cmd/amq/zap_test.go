//go:build unix

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestMain(m *testing.M) {
	if os.Getenv("AMQ_TEST_AMQ_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestZapExecsCompanionBesideAMQWithArgumentsAndExitUnchanged(t *testing.T) {
	for _, leadingGlobal := range []bool{false, true} {
		t.Run(fmt.Sprintf("leading_global_%t", leadingGlobal), func(t *testing.T) {
			amq, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir(amq)
			argvFile := filepath.Join(dir, "zap-argv-lines")
			companion := filepath.Join(dir, "amq-zap")
			script := fmt.Sprintf(`#!/bin/sh
printf '%%s\n' "$@" > '%s'
printf 'companion diagnostic\n' >&2
exit 23
`, argvFile)
			if err := os.WriteFile(companion, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			args := []string{"zap", "plan", "--help", "--literal", "--no-update-check"}
			if leadingGlobal {
				args = append([]string{"--no-update-check"}, args...)
			}
			cmd := exec.Command(amq, args...)
			cmd.Env = append(os.Environ(), "AMQ_TEST_AMQ_MAIN=1", "AMQ_NO_UPDATE_CHECK=1")
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			runErr := cmd.Run()
			var exitErr *exec.ExitError
			if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 23 {
				t.Fatalf("err=%v exit=%v stderr=%q", runErr, exitErr, stderr.String())
			}
			if stdout.Len() != 0 || stderr.String() != "companion diagnostic\n" {
				t.Fatalf("stdout=%q stderr=%q", stdout.String(), stderr.String())
			}
			raw, readErr := os.ReadFile(argvFile)
			if readErr != nil {
				t.Fatal(readErr)
			}
			lines := bytes.Split(bytes.TrimSuffix(raw, []byte{'\n'}), []byte{'\n'})
			got := make([]string, len(lines))
			for i, line := range lines {
				got[i] = string(line)
			}
			want := []string{"plan", "--help", "--literal", "--no-update-check"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("argv=%q want=%q", got, want)
			}
		})
	}
}
