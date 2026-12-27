package linkipc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

// The clock is synctest's fake one: the pause takes no time, and a deadlock
// fails at once.
func TestExchangeCarriesBothDirectionsAndOutlivesOpening(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		near, far := net.Pipe()
		question := bytes.Repeat([]byte("0123456789abcdef"), 4<<10)
		question = append(question, "last"...) // four bytes past one full frame
		served := make(chan error, 1)
		go func() {
			served <- func() error {
				var asked Request
				s, err := Accept(ctx, far, func(_ context.Context, req Request) error {
					asked = req
					return nil
				})
				if err != nil {
					return err
				}
				defer func() { _ = s.Close() }()
				if asked.Service != Zap || asked.Binding != "slot_A-7" {
					return fmt.Errorf("admitted %+v", asked)
				}
				got, err := io.ReadAll(s)
				if err != nil || !bytes.Equal(got, question) {
					return fmt.Errorf("question: %d bytes, %v", len(got), err)
				}
				time.Sleep(openLimit + time.Second)
				if _, err := io.WriteString(s, "answer"); err != nil {
					return err
				}
				return s.CloseWrite()
			}()
		}()

		s, err := Open(ctx, near, Request{Service: Zap, Binding: "slot_A-7", Budget: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if n, err := s.Write(question); n != len(question) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		if err := s.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		answer, err := io.ReadAll(s)
		if err != nil || string(answer) != "answer" {
			t.Fatalf("answer = %q, %v", answer, err)
		}
		if err := <-served; err != nil {
			t.Fatal(err)
		}
	})
}

// lateClose holds Close, as a goroutine that has recorded a failure but has not
// closed the connection yet.
type lateClose struct {
	net.Conn
	release chan struct{}
}

func (c lateClose) Close() error {
	<-c.release
	return c.Conn.Close()
}

// Review of this change: a reset after a cut data frame reached the peer as
// application data.
func TestResetAfterCutWriteAddsNoApplicationBytes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		near, far := net.Pipe()
		accepted := make(chan *Stream, 1)
		go func() {
			s, err := Accept(t.Context(), far, func(context.Context, Request) error { return nil })
			if err != nil {
				t.Error(err)
			}
			accepted <- s
		}()
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		held := lateClose{near, make(chan struct{})}
		s, err := Open(ctx, held, Request{Service: Mail, Binding: "a", Budget: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		peer := <-accepted
		if peer == nil {
			t.FailNow()
		}
		defer func() { _ = peer.Close() }()
		cut := make(chan struct{})
		go func() {
			_, _ = s.Write([]byte("0123456789"))
			close(cut)
			s.Reset()
			close(held.release)
		}()
		if _, err := io.ReadFull(peer, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		cancel()
		<-cut // the connection's own deadline ends the write inside its frame
		if rest, err := io.ReadAll(peer); len(rest) != 0 || err == nil {
			t.Fatalf("after the cut the peer read %q, %v", rest, err)
		}
	})
}

// Review of this change: a timeout inside admit's error hid its refusal from the
// accepting side.
func TestAcceptReturnsAdmitsOwnError(t *testing.T) {
	near, far := net.Pipe()
	opened := make(chan error, 1)
	go func() {
		_, err := Open(t.Context(), near, Request{Service: Who, Binding: "a", Budget: time.Second})
		opened <- err
	}()
	_, err := Accept(t.Context(), far, func(context.Context, Request) error {
		return fmt.Errorf("look up binding: %w: %w", RefusalBinding, os.ErrDeadlineExceeded)
	})
	if !errors.Is(err, RefusalBinding) {
		t.Fatalf("Accept = %v", err)
	}
	if err := <-opened; !errors.Is(err, RefusalBinding) {
		t.Fatalf("Open = %v", err)
	}
}
