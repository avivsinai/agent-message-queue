package agyidentity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type waitingForConversation struct{ error }

func (e waitingForConversation) Error() string { return e.error.Error() }

func (e waitingForConversation) Unwrap() error { return e.error }

type acquisitionCleanupError struct{ error }

// WaitingForConversation marks an already proven child-stop and post-Wait
// inspection. Other deadlines are not displayed with this waiting text.
// Errors from proving that stop are never relabeled as an init wait.
func WaitingForConversation(err error) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var failed acquisitionCleanupError
	if errors.As(err, &failed) {
		return err
	}
	return waitingForConversation{error: err}
}

type acquisitionDeadlineError struct {
	text  string
	cause error
}

func (e acquisitionDeadlineError) Error() string { return e.text }

func (e acquisitionDeadlineError) Unwrap() error { return e.cause }

// AcquisitionDeadlineError names the provider's init-conversation_id
// handshake instead of relying on a context's timer text. It preserves all
// underlying identity/lifecycle errors for errors.Is / errors.As callers.
func AcquisitionDeadlineError(bound time.Duration, err error) error {
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var pending waitingForConversation
	if !errors.As(err, &pending) {
		return err
	}
	text := fmt.Sprintf("Google CLI did not report its conversation within %s", bound)
	return acquisitionDeadlineError{text: text, cause: err}
}
