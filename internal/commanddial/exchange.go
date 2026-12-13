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

// DualError preserves an unsuccessful protocol exchange and the transport's
// unsuccessful exit independently for caller-specific exit mapping.
type DualError struct {
	Protocol error
	Child    error
}

func (e *DualError) Error() string { return e.Protocol.Error() }
func (e *DualError) Unwrap() []error {
	return []error{e.Protocol, e.Child}
}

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

// Transport exposes the command's protocol pipes. CloseWrite tells the child
// that the caller has finished its request and lets one-way exchanges end
// without waiting for an idle timer.
type Transport struct {
	io.Reader
	io.Writer
	closeWrite func() error
}

func (t Transport) CloseWrite() error { return t.closeWrite() }

// Exchange starts argv and calls protocol with its duplex standard pipes.
// The child is killed on cancellation or an unsuccessful exchange. When both
// the protocol and the child fail, the selected child-exit policy applies.
func Exchange(parent context.Context, cfg Config, args []string, opts Options, protocol func(context.Context, Transport) error) error {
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
	if opts.IdleTimeout > 0 {
		reader = &idleReader{
			reader:  stdout,
			timeout: opts.IdleTimeout,
			close: func() {
				_ = KillGroup(child.cmd)
				_ = stdout.Close()
			},
		}
	}
	rw := Transport{Reader: reader, Writer: stdin, closeWrite: stdin.Close}
	exchangeErr := protocol(ctx, rw)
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
	if exchangeErr != nil && waitErr != nil && opts.PreserveChildExit && !IsIdleTimeout(exchangeErr) {
		return &DualError{Protocol: exchangeErr, Child: waitErr}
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
		if got.n > 0 {
			return got.n, got.err
		}
		return 0, errIdleTimeout
	}
}

// IsIdleTimeout reports an expired per-read idle bound.
func IsIdleTimeout(err error) bool { return errors.Is(err, errIdleTimeout) }
