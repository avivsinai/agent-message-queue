// Package commanddial runs an operator-selected command transport and
// exchanges a protocol over its standard pipes.
package commanddial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// Config identifies the operator-selected executable and its stored PATH.
type Config struct {
	Argv []string
	Path string
}

// Options bounds an exchange. A zero TotalTimeout leaves its lifetime to the
// parent context. IdleTimeout applies independently to every protocol read.
// PreserveChildExit gives the caller the transport's exit error when both the
// protocol and an unsuccessful, non-idle exchange fail.
type Options struct {
	IdleTimeout       time.Duration
	TotalTimeout      time.Duration
	PreserveChildExit bool
}

// ErrTransportMissing marks an executable that could not be found.
var ErrTransportMissing = errors.New("dial transport missing")

// TimeoutError reports an expired total exchange deadline.
type TimeoutError struct {
	Stderr string
}

func (e *TimeoutError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("command dial timed out: %s", e.Stderr)
	}
	return "command dial timed out"
}

// Exchange starts argv and calls protocol with its duplex standard pipes.
// The child is killed on cancellation or an unsuccessful exchange. When both
// the protocol and the child fail, it returns the child's wait error.
func Exchange(parent context.Context, cfg Config, args []string, opts Options, protocol func(context.Context, io.ReadWriter) error) error {
	ctx := parent
	cancel := func() {}
	if opts.TotalTimeout > 0 {
		ctx, cancel = context.WithTimeout(parent, opts.TotalTimeout)
	}
	defer cancel()
	child, stdin, stdout, err := Start(ctx, cfg, args, nil, nil, false)
	if err != nil {
		return err
	}
	defer child.Finish(stdin, stdout)
	cancelDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = KillGroup(child.cmd)
			_ = stdin.Close()
			_ = stdout.Close()
		case <-cancelDone:
		}
	}()
	defer close(cancelDone)
	var reader io.Reader = stdout
	var idleDone chan struct{}
	if opts.IdleTimeout > 0 {
		idleDone = make(chan struct{})
		reader = &idleReader{
			reader:  stdout,
			timeout: opts.IdleTimeout,
			done:    idleDone,
			close: func() {
				_ = KillGroup(child.cmd)
				_ = stdout.Close()
			},
		}
	}
	rw := struct {
		io.Reader
		io.Writer
	}{reader, stdin}
	exchangeErr := protocol(ctx, rw)
	if idleDone != nil {
		<-idleDone
	}
	_ = stdin.Close()
	_ = stdout.Close()
	// A transport may exit while leaving a descendant with the protocol or
	// stderr pipe. Kill an unsuccessful or expired exchange's group before
	// final waits. A successful direct child is allowed to exit normally.
	var cleanupErr error
	if exchangeErr != nil || ctx.Err() != nil {
		cleanupErr = KillGroup(child.cmd)
	}
	waitErr := child.Wait(ctx)
	if cleanupErr != nil && exchangeErr == nil && waitErr == nil {
		return fmt.Errorf("dial descendant cleanup: %w", cleanupErr)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &TimeoutError{Stderr: child.Stderr()}
	}
	if exchangeErr != nil && (waitErr == nil || IsIdleTimeout(exchangeErr) || !opts.PreserveChildExit) {
		return exchangeErr
	}
	return waitErr
}

var errIdleTimeout = errors.New("command dial idle timeout")

type idleResult struct {
	n   int
	err error
}

type idleReader struct {
	reader  io.Reader
	timeout time.Duration
	done    chan struct{}
	close   func()
}

func (r *idleReader) Read(p []byte) (int, error) {
	result := make(chan idleResult, 1)
	go func() {
		n, err := r.reader.Read(p)
		result <- idleResult{n: n, err: err}
	}()
	timer := time.NewTimer(r.timeout)
	defer timer.Stop()
	select {
	case got := <-result:
		return got.n, got.err
	case <-timer.C:
		r.close()
		got := <-result
		close(r.done)
		if got.n > 0 {
			return got.n, got.err
		}
		return 0, errIdleTimeout
	}
}

// IsIdleTimeout reports an expired per-read idle bound.
func IsIdleTimeout(err error) bool { return errors.Is(err, errIdleTimeout) }
