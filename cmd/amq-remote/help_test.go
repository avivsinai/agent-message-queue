package main

import (
	"bytes"
	"io"
	"testing"
)

// Bead agent-message-queue-8m79. On main the three lifecycle commands
// returned a usage exit (2) on --help, printing the flag list to stderr
// (or nowhere, in share's case). The fix matches every CLI in the repo:
// help on stdout, exit 0.
func TestServeUpShareHelpExitsZero(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func([]string, io.Writer, io.Writer) (int, error)
	}{
		{"serve", serve},
		{"share", share},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := &bytes.Buffer{}
			errOut := &bytes.Buffer{}
			code, err := tc.fn([]string{"--help"}, out, errOut)
			if code != 0 {
				t.Fatalf("%s --help exited %d err=%v; stdout=%q stderr=%q", tc.name, code, err, out.String(), errOut.String())
			}
			if errOut.Len() != 0 {
				t.Fatalf("%s --help also printed to stderr: %q", tc.name, errOut.String())
			}
			if out.Len() == 0 {
				t.Fatalf("%s --help printed nothing to stdout", tc.name)
			}
		})
	}
	// up needs a spawner factory to avoid respawning the test binary.
	tc := struct {
		name string
		fn   func([]string, io.Writer, io.Writer) (int, error)
	}{"up", func(args []string, stdout, stderr io.Writer) (int, error) {
		return up(args, stdout, stderr, func(string) spawner { return nil })
	}}
	out := &bytes.Buffer{}
	errOut := &bytes.Buffer{}
	code, err := tc.fn([]string{"--help"}, out, errOut)
	if code != 0 {
		t.Fatalf("up --help exited %d err=%v", code, err)
	}
	if out.Len() == 0 {
		t.Fatal("up --help printed nothing to stdout")
	}
	if errOut.Len() != 0 {
		t.Fatalf("up --help also printed to stderr: %q", errOut.String())
	}
}
