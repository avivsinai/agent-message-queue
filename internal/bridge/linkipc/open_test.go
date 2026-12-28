package linkipc

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// Review found that a 100 ms open still reached admission when the last
// binding byte arrived after 200 ms. Both delays use the synctest clock.
func TestExpiredOpenCannotReachAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn, peer := net.Pipe()
		done := make(chan struct{})
		defer func() {
			_ = conn.Close()
			<-done
		}()
		go func() {
			defer close(done)
			defer func() { _ = peer.Close() }()
			time.Sleep(50 * time.Millisecond)
			// Version 1, OPEN, six bytes: mail, 100 ms, one binding byte.
			_, _ = peer.Write([]byte{1, 1, 0, 0, 0, 6, 1, 0, 0, 0, 100})
			time.Sleep(150 * time.Millisecond)
			_, _ = peer.Write([]byte("a"))
			_, _ = io.Copy(io.Discard, peer)
		}()

		start := time.Now()
		called := false
		s, err := Accept(t.Context(), conn, func(context.Context, Request) error {
			called = true
			return nil
		})
		if s != nil {
			_ = s.Close()
		}
		if elapsed := time.Since(start); called || !errors.Is(err, context.DeadlineExceeded) || elapsed != 100*time.Millisecond {
			t.Fatalf("100 ms open returned after %v: admitted=%t err=%v", elapsed, called, err)
		}
	})
}
