//go:build unix

package main

import (
	"fmt"
	"os"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// deadlineStdin duplicates the inherited descriptor so changing its flags does
// not change the operator's stdin. A nonblocking duplicate is pollable by Go,
// which makes read deadlines interrupt a pending Noise read.
func deadlineStdin() (*os.File, error) {
	fd, err := unix.Dup(0)
	if err != nil {
		return nil, fmt.Errorf("duplicate listen stdin: %w", err)
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("pollable listen stdin: %w", err)
	}
	file := os.NewFile(uintptr(fd), "amq-bridge-listen-stdin")
	if file == nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("wrap listen stdin")
	}
	return file, nil
}

func listenWithIdleTimeout(root, peer string, timeout time.Duration) error {
	input, err := deadlineStdin()
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	reader := &deadlineReader{file: input, timeout: timeout}
	err = syncStdio(root, peer, false, reader, os.Stdout)
	if err != nil && reader.expired() {
		return commandError{code: 4, err: fmt.Errorf("bridge listen idle timeout: %w", err)}
	}
	return err
}

type deadlineReader struct {
	file    *os.File
	timeout time.Duration
	mu      sync.Mutex
	lastErr error
}

func (r *deadlineReader) Read(buf []byte) (int, error) {
	if err := r.file.SetReadDeadline(time.Now().Add(r.timeout)); err != nil {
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
