package main

import (
	"bytes"
	"os"
	"testing"
)

func drainTestPipe(r *os.File) <-chan string {
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r)
		_ = r.Close()
		done <- buf.String()
	}()
	return done
}

func captureTestStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	out := drainTestPipe(r)
	runErr := fn()
	os.Stdout = old
	_ = w.Close()
	return <-out, runErr
}

func captureTestStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	out := drainTestPipe(r)
	runErr := fn()
	os.Stderr = old
	_ = w.Close()
	return <-out, runErr
}

func captureTestOutput(t *testing.T, fn func()) (stdout, stderr string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	rOut, wOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	rErr, wErr, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = wOut, wErr
	out, errOut := drainTestPipe(rOut), drainTestPipe(rErr)
	fn()
	os.Stdout, os.Stderr = oldOut, oldErr
	_ = wOut.Close()
	_ = wErr.Close()
	return <-out, <-errOut
}

func TestCaptureTestStdoutReadsBothChannelsWhileCommandRuns(t *testing.T) {
	want := bytes.Repeat([]byte("x"), 1<<20)
	gotOut, gotErr := captureTestOutput(t, func() {
		_, _ = os.Stdout.Write(want)
		_, _ = os.Stderr.Write(want)
	})
	if !bytes.Equal([]byte(gotOut), want) || !bytes.Equal([]byte(gotErr), want) {
		t.Fatalf("got stdout %d and stderr %d bytes, want %d each", len(gotOut), len(gotErr), len(want))
	}
}
