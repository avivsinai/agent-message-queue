package main

import (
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
	// SHORTCUT: a reader that never reaches EOF keeps this goroutine alive;
	// current callers use in-memory readers. Use an interruptible reader
	// before adding streaming input.
	go func() {
		_, err := io.Copy(s.writer, s.input)
		if ignoreStdinCopyError(err) {
			err = nil
		}
		_ = s.writer.Close()
		s.result <- err
	}()
}

func (s *commandStdin) close() {
	if s == nil {
		return
	}
	_ = s.reader.Close()
	_ = s.writer.Close()
}

func (s *commandStdin) resultErr() error {
	if s == nil || s.result == nil {
		return nil
	}
	select {
	case err := <-s.result:
		return err
	default:
		return nil
	}
}
