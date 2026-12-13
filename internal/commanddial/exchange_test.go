//go:build unix

package commanddial

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExchangeIdleTimeoutIsPerRead(t *testing.T) {
	transport := filepath.Join(t.TempDir(), "transport")
	script := "#!/bin/sh\nprintf 'ready\\n'\nsleep 0.05\nprintf 'next\\n'\nsleep 1\n"
	if err := os.WriteFile(transport, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := Exchange(ctx, Config{Argv: []string{transport}, Path: os.Getenv("PATH")}, nil, Options{IdleTimeout: 200 * time.Millisecond}, func(_ context.Context, rw io.ReadWriter) error {
		reader := bufio.NewReader(rw)
		for _, want := range []string{"ready\n", "next\n"} {
			line, err := reader.ReadString('\n')
			if err != nil {
				return err
			}
			if line != want {
				t.Errorf("protocol line = %q, want %q", line, want)
			}
		}
		_, err := reader.ReadByte()
		return err
	})
	if !IsIdleTimeout(err) {
		t.Fatalf("exchange error = %v, want idle timeout", err)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatal("per-read idle timeout consumed the parent deadline")
	}
}
