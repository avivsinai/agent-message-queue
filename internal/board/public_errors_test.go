package board

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestPublicCommandDetailUsesOnlyTypedFacts(t *testing.T) {
	for _, test := range []struct {
		name, want string
		err        error
	}{
		{name: "free text", err: errors.New("HTTP 502"), want: "read failed"},
		{name: "keyed path", err: errors.New("root=/private/project"), want: "read failed"},
		{name: "file URI", err: errors.New("file:///private/project"), want: "read failed"},
		{name: "permission", err: &os.PathError{Op: "open", Path: "relative/private", Err: os.ErrPermission}, want: "read failed: permission denied"},
		{name: "not found", err: &os.PathError{Op: "open", Path: "relative/private", Err: os.ErrNotExist}, want: "read failed: not found"},
		{name: "timeout", err: timeoutError{}, want: "read failed: timeout"},
		{name: "deadline", err: context.DeadlineExceeded, want: "read failed: deadline exceeded"},
		{name: "cancellation", err: context.Canceled, want: "read failed: context canceled"},
		{name: "exit code", err: exitcode.WithExitCode(7, errors.New("private stderr")), want: "read failed (exit 7)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := PublicCommandDetail("read failed", test.err); got != test.want {
				t.Fatalf("PublicCommandDetail() = %q, want %q", got, test.want)
			}
		})
	}
}

type timeoutError struct{}

func (timeoutError) Error() string { return "private timeout detail" }
func (timeoutError) Timeout() bool { return true }
