package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// The group-3 courier commands and ring adapters leave in the next release
// (bead agent-message-queue-32u3.g3): each prints its warning once, on
// stderr, before doing anything else.
func TestCourierCommandsWarnRemovalOnStderr(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func() error
		want string
	}{
		{
			name: "ring",
			run: func() error {
				return runRing([]string{"grokbot", "--key-file", "/tmp/amq-ring-test.json", "some-agent", "1"})
			},
			want: "amq-bridge ring leaves in the next release",
		},
		{
			// Every invocation warns, including the no-adapter usage error.
			name: "ring without adapter",
			run:  func() error { return runRing([]string{}) },
			want: "amq-bridge ring leaves in the next release",
		},
		{
			name: "enqueue",
			run:  func() error { return runEnqueue([]string{}) },
			want: "amq-bridge enqueue leaves in the next release",
		},
		{
			name: "sync",
			run:  func() error { return runSync([]string{}) },
			want: "amq-bridge sync leaves in the next release",
		},
		{
			name: "up",
			run:  func() error { return runUp([]string{"--root", t.TempDir(), "--ensure"}) },
			want: "amq-bridge up leaves in the next release",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			oldStderr := os.Stderr
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			os.Stderr = w
			runErr := test.run()
			_ = w.Close()
			os.Stderr = oldStderr
			var buf bytes.Buffer
			if _, err := buf.ReadFrom(r); err != nil {
				t.Fatal(err)
			}
			stderr := buf.String()
			if !strings.Contains(stderr, test.want) {
				t.Fatalf("stderr = %q, want removal warning %q (run err %v)", stderr, test.want, runErr)
			}
			if strings.Count(stderr, "leaves in the next release") != 1 {
				t.Fatalf("warning must print once per process, got %q", stderr)
			}
		})
	}
}
