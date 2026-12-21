// Package exitcode defines the AMQ command exit codes and the errors that
// carry them.
package exitcode

import (
	"errors"
	"fmt"
)

// ErrWriteUnadmitted identifies a queue write refused because the caller holds
// no admission for a fenced root.
var ErrWriteUnadmitted = errors.New("write unadmitted")

// Exit codes for CLI commands.
// These provide semantic meaning for scripting and automation.
const (
	// ExitSuccess indicates the command completed successfully.
	ExitSuccess = 0

	// ExitError indicates a general error occurred.
	ExitError = 1

	// ExitUsage indicates invalid arguments or flags were provided.
	ExitUsage = 2

	// ExitNotFound indicates a requested resource was not found
	// (message, config, agent, etc.).
	ExitNotFound = 3

	// ExitTimeout indicates a timeout occurred (watch, monitor commands).
	ExitTimeout = 4

	// ExitContextMismatch indicates a valid command was blocked because its
	// resolved root or actor conflicts with the pinned AMQ session context.
	ExitContextMismatch = 5

	// ExitActionRequired indicates the command cannot proceed without an
	// operator action (stale conversation token, Inspect unknown, untrusted
	// config digest, refused committed-command shape, blocked auto-rebind).
	ExitActionRequired = 6
)

// SilentExitError preserves a companion's status after it wrote its own
// diagnostic. The amq entry point prints no second line for it.
type SilentExitError struct{ Code int }

func (e *SilentExitError) Error() string { return fmt.Sprintf("exit code %d", e.Code) }

// SessionContextError identifies an unsafe or incoherent mailbox context.
// It is distinct from a usage error: the command syntax was valid.
type SessionContextError struct {
	Message string
}

func (e *SessionContextError) Error() string { return e.Message }

// ExitCodeError wraps an error with a specific exit code.
type ExitCodeError struct {
	Code int
	Err  error
}

func (e *ExitCodeError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return fmt.Sprintf("exit code %d", e.Code)
}

func (e *ExitCodeError) Unwrap() error {
	return e.Err
}

// GetExitCode extracts the exit code from an error.
// Returns ExitSuccess (0) if err is nil.
// A refused queue write requires action even when a caller wraps it.
// Otherwise return the wrapped code for an *ExitCodeError.
// Returns ExitError (1) for all other errors.
func GetExitCode(err error) int {
	if err == nil {
		return ExitSuccess
	}
	if errors.Is(err, ErrWriteUnadmitted) {
		return ExitActionRequired
	}
	var silentExit *SilentExitError
	if errors.As(err, &silentExit) {
		return silentExit.Code
	}
	var exitErr *ExitCodeError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	return ExitError
}

// WithExitCode wraps an error with a specific exit code.
func WithExitCode(code int, err error) error {
	if err == nil {
		return nil
	}
	return &ExitCodeError{Code: code, Err: err}
}

// UsageError creates an error with ExitUsage code.
func UsageError(format string, args ...any) error {
	return &ExitCodeError{
		Code: ExitUsage,
		Err:  fmt.Errorf(format, args...),
	}
}

// NotFoundError creates an error with ExitNotFound code.
func NotFoundError(format string, args ...any) error {
	return &ExitCodeError{
		Code: ExitNotFound,
		Err:  fmt.Errorf(format, args...),
	}
}

// TimeoutError creates an error with ExitTimeout code.
func TimeoutError(format string, args ...any) error {
	return &ExitCodeError{
		Code: ExitTimeout,
		Err:  fmt.Errorf(format, args...),
	}
}

// ContextMismatchError creates an error with ExitContextMismatch code.
func ContextMismatchError(format string, args ...any) error {
	return &ExitCodeError{
		Code: ExitContextMismatch,
		Err:  &SessionContextError{Message: fmt.Sprintf(format, args...)},
	}
}

// ActionRequiredError creates an error with ExitActionRequired code.
func ActionRequiredError(format string, args ...any) error {
	return &ExitCodeError{
		Code: ExitActionRequired,
		Err:  fmt.Errorf(format, args...),
	}
}
