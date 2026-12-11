//go:build unix

package main

import "github.com/avivsinai/agent-message-queue/internal/lock"

func tryExchangeLock(path string) (func(), bool, error) {
	return lock.TryExclusive(path)
}
