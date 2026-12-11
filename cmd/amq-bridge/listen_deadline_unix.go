//go:build unix

package main

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

func listenWithIdleTimeout(root, peer string, timeout time.Duration) error {
	reader := &deadlineReader{file: os.Stdin, timeout: timeout}
	err := syncStdio(root, peer, false, reader, os.Stdout)
	if err != nil && reader.expired() {
		return commandError{code: 4, err: fmt.Errorf("bridge listen idle timeout: %w", err)}
	}
	return err
}

// deadlineReader polls readiness without changing the inherited descriptor's
// status flags. Once readable, an ordinary read consumes available protocol
// bytes; a new idle bound starts before the next frame read.
type deadlineReader struct {
	file    *os.File
	timeout time.Duration
	mu      sync.Mutex
	lastErr error
}

func (r *deadlineReader) Read(buf []byte) (int, error) {
	fd := int(r.file.Fd())
	deadline := time.Now().Add(r.timeout)
	var ready int
	var err error
	for {
		var set unix.FdSet
		set.Set(fd)
		remaining := time.Until(deadline)
		if remaining <= 0 {
			ready = 0
			err = nil
			break
		}
		wait := unix.NsecToTimeval(remaining.Nanoseconds())
		ready, err = unix.Select(fd+1, &set, nil, nil, &wait)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil {
		return 0, err
	}
	if ready == 0 {
		err = os.ErrDeadlineExceeded
		r.mu.Lock()
		r.lastErr = err
		r.mu.Unlock()
		return 0, err
	}
	n, err := r.file.Read(buf)
	r.mu.Lock()
	r.lastErr = err
	r.mu.Unlock()
	return n, err
}

func (r *deadlineReader) expired() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return os.IsTimeout(r.lastErr)
}
