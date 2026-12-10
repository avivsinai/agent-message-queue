//go:build !unix

package main

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"
)

func listenWithIdleTimeout(root, peer string, timeout time.Duration) error {
	var expired atomic.Bool
	timer := time.AfterFunc(timeout, func() {
		expired.Store(true)
		_ = os.Stdin.Close()
	})
	defer timer.Stop()
	reader := &idleResetReader{reader: os.Stdin, reset: func() { timer.Reset(timeout) }}
	err := syncStdio(root, peer, false, reader, os.Stdout)
	if err != nil && expired.Load() {
		return commandError{code: 4, err: fmt.Errorf("bridge listen idle timeout: %w", err)}
	}
	return err
}
