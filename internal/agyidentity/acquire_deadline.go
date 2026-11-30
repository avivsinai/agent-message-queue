package agyidentity

import (
	"context"
	"errors"
	"fmt"
	"time"
)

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
	text := fmt.Sprintf("Google CLI did not report its conversation within %s", bound)
	if line := providerStderrLine(err); line != "" {
		text += "; it said: " + line
	}
	return acquisitionDeadlineError{text: text, cause: err}
}
