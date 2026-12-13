package claude

import (
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
)

func learningProjectRoot(repository gate.Repository, cwd string) string {
	if repository.GitIdentityResolved {
		return repository.CommonDir
	}
	if repository.NotGitRepository {
		return cwd
	}
	return ""
}

// recordGateLearning is deliberately separate from the gate result. Learning
// failures are local diagnostics only and never change permission behavior.
func recordGateLearning(scope *gateScope, data []byte, result gate.Result, projectRoot string) {
	defer func() {
		if recover() != nil {
			fmt.Fprintln(os.Stderr, "permission learning: internal error")
		}
	}()
	if len(data) > 64<<10 {
		fmt.Fprintln(os.Stderr, "permission learning: input exceeds 64 KiB")
		return
	}
	event, err := permlearn.ParseAtRoot(data, time.Now(), projectRoot)
	var evicted []permlearn.PatternKey
	if err == nil {
		event.Denied = result.Decision == gate.Deny
		if scope == nil {
			err = fmt.Errorf("permission learning store is unavailable")
		} else {
			evicted, err = permlearn.RecordEvent(scope.root, event)
		}
	}
	if err == nil {
		permlearn.LogEvictions(evicted)
		return
	}
	message := []rune(gate.Redact(err.Error()))
	if len(message) > 256 {
		message = append(message[:253], '.', '.', '.')
	}
	fmt.Fprintf(os.Stderr, "permission learning: %s\n", string(message))
}
