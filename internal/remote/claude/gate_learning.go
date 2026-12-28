package claude

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/gate"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

// LearningQuestionMailbox returns the verified phone target only when the
// effective policy is readable and enabled, the complete current hook group
// uses one executable, and a live mailbox binding is present. Publication and
// status share this predicate so neither can claim ownership without the other.
func LearningQuestionMailbox(home, rootPath, actor, session string) (string, error) {
	if rootPath == "" || actor == "" {
		return "", nil
	}
	policy, err := gateconfig.RootAtPath(rootPath, sessionguard.VerifyEnvPinOn)
	if err != nil {
		return "", err
	}
	if !policy.Enabled || !InstalledGateLearningHook(home) {
		return "", nil
	}
	return dialog.FindMailboxBinding(rootPath, actor, session)
}

func runGateDeniedHook(home string, data []byte, in permissionInput) int {
	if in.ToolName == "" || in.Cwd == "" {
		learningDiagnostic(fmt.Errorf("denied permission event requires tool_name and cwd"))
		return 0
	}
	scope, err := openGateScope(home, in.SessionID)
	if err != nil {
		learningDiagnostic(err)
		return 0
	}
	defer scope.Close()
	if scope.readErr != nil {
		learningDiagnostic(scope.readErr)
		return 0
	}
	if !scope.policy.Enabled {
		return 0
	}
	// Auto mode can deny a call after the gate asked and before any prompt.
	// Close that reservation, or it blocks the same call until it expires.
	if store := scope.Store(); store != nil && in.ToolUseID != "" && len(in.ToolInput) != 0 {
		identity := actiongate.ToolIdentity{Actor: scope.actor, Session: in.SessionID,
			Harness: harnessClaude, ToolName: in.ToolName, ToolCallID: in.ToolUseID, Input: in.ToolInput}
		if _, err := store.CompleteNativeTool(identity, false, time.Now()); err != nil {
			_, _ = fmt.Fprintf(os.Stderr, "gate completion: %v\n", err)
		}
	}
	facts, err := gateHookFacts(context.Background(), in, scope.policy, scope.factScope())
	if err != nil {
		learningDiagnostic(err)
		return 0
	}
	recordGateLearning(scope, data, gate.Result{Decision: gate.Deny}, learningProjectRoot(facts.Repository, in.Cwd))
	return 0
}

func learningDiagnostic(err error) {
	message := []rune(gate.Redact(err.Error()))
	if len(message) > 256 {
		message = append(message[:253], '.', '.', '.')
	}
	fmt.Fprintf(os.Stderr, "permission learning: %s\n", string(message))
}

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
		if scope.phone {
			settingsPath, settingsVia := "", ""
			if home, homeErr := os.UserHomeDir(); homeErr == nil {
				settingsPath, settingsVia, _ = AutoModeSettingsLocation(home)
			}
			err = permlearn.PublishWithSettings(scope.root, scope.actor, event, time.Now(), settingsPath, settingsVia)
		}
	}
	if err == nil {
		return
	}
	learningDiagnostic(err)
}
