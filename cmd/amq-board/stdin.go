package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
)

// commandStdin is an explicit non-file stdin pipe. cmd.Wait never waits for
// its copy goroutine; forced close releases the child and the output drain.
type commandStdin struct {
	reader, writer *os.File
	input          io.Reader
	result         chan error
}

type stdinWriteError struct{ err error }

func (e *stdinWriteError) Error() string { return e.err.Error() }
func (e *stdinWriteError) Unwrap() error { return e.err }

type stdinChildWriter struct{ writer io.Writer }

func (w stdinChildWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	if err != nil {
		return n, &stdinWriteError{err: err}
	}
	return n, nil
}

func prepareCommandStdin(cmd *exec.Cmd, input io.Reader) (*commandStdin, error) {
	if input == nil {
		return nil, nil
	}
	if file, ok := input.(*os.File); ok {
		cmd.Stdin = file
		return nil, nil
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdin = reader
	return &commandStdin{reader: reader, writer: writer, input: input}, nil
}

func (s *commandStdin) start() {
	if s == nil {
		return
	}
	_ = s.reader.Close()
	s.result = make(chan error, 1)
	// SHORTCUT: a reader that blocks in Read blocks the runner in finish;
	// current callers use in-memory readers. Use an interruptible reader
	// before adding streaming input.
	go func() {
		_, err := io.Copy(stdinChildWriter{writer: s.writer}, s.input)
		var writeErr *stdinWriteError
		if errors.As(err, &writeErr) && ignoreStdinCopyError(writeErr.err) {
			err = nil
		}
		s.result <- err
		_ = s.writer.Close()
	}()
}

func (s *commandStdin) close() {
	if s == nil {
		return
	}
	_ = s.reader.Close()
	_ = s.writer.Close()
}

func (s *commandStdin) finish() error {
	if s == nil || s.result == nil {
		return nil
	}
	_ = s.writer.Close()
	return <-s.result
}
