package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var errExchangeBusy = errors.New("bridge exchange busy")

type exchangeLock struct {
	release func()
}

func acquireExchangeLock(root, peer string) (*exchangeLock, error) {
	if err := os.MkdirAll(filepath.Join(root, "bridge", "exchange"), 0o700); err != nil {
		return nil, err
	}
	release, ok, err := tryExchangeLock(filepath.Join(root, "bridge", "exchange", peer+".lock"))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w for peer %s", errExchangeBusy, peer)
	}
	return &exchangeLock{release: release}, nil
}

func (l *exchangeLock) Close() {
	if l.release != nil {
		l.release()
	}
}

type commandError struct {
	code int
	err  error
}

func (e commandError) Error() string { return e.err.Error() }
func (e commandError) Unwrap() error { return e.err }
