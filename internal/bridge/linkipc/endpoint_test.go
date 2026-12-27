//go:build darwin || linux

package linkipc

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// Bytes cross the real local sockets of one user in both directions, and each
// side learns that the other has finished.
func TestAdapterExchangesBytesWithTheCompanionSocket(t *testing.T) {
	t.Setenv("HOME", testenv.ShortSocketDir(t, "link"))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	listener, err := ListenCompanion()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	question := bytes.Repeat([]byte("opaque\x00\xff\n"), 20<<10)
	served := make(chan error, 1)
	go func() {
		served <- func() error {
			caller, err := listener.Accept()
			if err != nil {
				return err
			}
			c, err := caller.Open(ctx, func(context.Context, Request) error { return nil })
			if err != nil {
				return err
			}
			defer func() { _ = c.Close() }()
			// The answer starts only after the question has ended.
			got, err := io.ReadAll(c)
			if err != nil {
				return err
			}
			if _, err := c.Write(got); err != nil {
				return err
			}
			return c.CloseWrite()
		}()
	}()

	c, err := DialCompanion(ctx, Request{Service: Mail, Binding: "peer_1", Budget: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.Write(question); err != nil {
		t.Fatal(err)
	}
	if err := c.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(c)
	if err != nil || !bytes.Equal(got, question) {
		t.Fatalf("answer: %d bytes, %v", len(got), err)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
}
