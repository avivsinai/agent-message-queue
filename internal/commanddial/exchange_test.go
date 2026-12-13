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

// Review finding on #2435: idle-enabled success must not wait for its timer.
func TestExchangeIdleSuccessReturnsBeforeItsDeadline(t *testing.T) {
	transport := filepath.Join(t.TempDir(), "transport")
	if err := os.WriteFile(transport, []byte("#!/bin/sh\nprintf done\ncat >/dev/null\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := Exchange(context.Background(), Config{Argv: []string{transport}, Path: os.Getenv("PATH")}, nil, Options{IdleTimeout: time.Second}, func(_ context.Context, rw Transport) error {
		if err := rw.CloseWrite(); err != nil {
			return err
		}
		payload, err := io.ReadAll(rw)
		if err != nil {
			return err
		}
		if string(payload) != "done" {
			t.Errorf("payload = %q, want done", payload)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("exchange: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("successful idle-enabled exchange took %s", elapsed)
	}
}

func TestExchangeIdleTimeoutIsPerRead(t *testing.T) {
	transport := filepath.Join(t.TempDir(), "transport")
	script := "#!/bin/sh\nprintf 'ready\\n'\nsleep 0.05\nprintf 'next\\n'\nsleep 1\n"
	if err := os.WriteFile(transport, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := Exchange(ctx, Config{Argv: []string{transport}, Path: os.Getenv("PATH")}, nil, Options{IdleTimeout: 200 * time.Millisecond}, func(_ context.Context, rw Transport) error {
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
