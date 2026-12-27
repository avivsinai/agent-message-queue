package linkipc

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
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
