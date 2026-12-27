//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"io"

	"github.com/libp2p/go-libp2p/core/network"
)

// copyBuffer is the memory of one direction of one exchange.
const copyBuffer = 32 << 10

// side is one end of an exchange in this process.
type side interface {
	io.ReadWriter
	CloseWrite() error
	Reset()
}

// remoteSide is the network end.
type remoteSide struct{ network.MuxedStream }

func (r remoteSide) Reset() { _ = r.MuxedStream.Reset() }

// Read returns data without an error, and the state of the stream with the
// next call. The multiplexer reports the end of its session together with
// data that it has already received, and the end of a session can be io.EOF
// before the peer has finished. Only an io.EOF without data is a finish.
func (r remoteSide) Read(p []byte) (int, error) {
	n, err := r.MuxedStream.Read(p)
	if n > 0 {
		return n, nil
	}
	return 0, err
}

// pump copies both directions until each has finished, and passes each finish
// on. The first failure, or the end of ctx, resets both sides. It returns after
// both workers have stopped.
func pump(ctx context.Context, a, b side) error {
	reset := func() {
		a.Reset()
		b.Reset()
	}
	stop := context.AfterFunc(ctx, reset)
	defer stop()
	done := make(chan error, 2)
	go func() { done <- copyHalf(a, b) }()
	go func() { done <- copyHalf(b, a) }()
	first := <-done
	if first != nil {
		reset()
	}
	second := <-done
	if first == nil && second != nil {
		reset()
	}
	if ctx.Err() != nil && (first != nil || second != nil) {
		return context.Cause(ctx)
	}
	if first != nil {
		return first
	}
	return second
}

func copyHalf(to, from side) error {
	buf := make([]byte, copyBuffer)
	for {
		n, err := from.Read(buf)
		if n > 0 {
			if _, err := to.Write(buf[:n]); err != nil {
				return err
			}
		}
		// A wrapped io.EOF describes a lost session, not a finish.
		if err == io.EOF { //nolint:errorlint
			return to.CloseWrite()
		}
		if err != nil {
			return errors.Join(errLost, err)
		}
	}
}

var errLost = errors.New("connection lost")
