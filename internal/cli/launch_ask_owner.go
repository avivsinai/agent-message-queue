package cli

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func launchTrustText(request launch.ReconcileRequest, plan launch.Plan, digest string) (string, error) {
	return launch.SeatReplaceTrustText(launch.SeatReplaceRequest{
		ProjectRoot: request.ProjectRoot,
		Session:     request.Session,
		AMQPath:     request.AMQPath,
		Config:      request.Config,
	}, plan, digest)
}

// requestLaunchApproval validates the ordinary launch twice without a lease or
// mutation. The second pass bypasses only the trust gate so non-trust admission
// failures, including a live seat under the default refuse policy, are visible
// before an owner request is saved.
func requestLaunchApproval(sessionRoot string, request launch.ReconcileRequest, first launch.ReconcileResult) error {
	if first.Plan == nil || first.SemanticDigest == "" {
		return ActionRequiredError("launch request has no valid plan: %s", launchRequestRefusal(first))
	}
	if first.Reason != "untrusted_config_digest" {
		if first.AggregateCode == ExitSuccess {
			return ActionRequiredError("launch plan %s is already trusted; no owner request is needed", first.SemanticDigest)
		}
		return ActionRequiredError("launch request refused before trust: %s", launchRequestRefusal(first))
	}

	validated := request
	validated.DryRun = true
	validated.TrustStore = nil
	validated.ConfirmTrust = func(_ launch.Plan, current string) (bool, error) {
		return current == first.SemanticDigest, nil
	}
	validated.ConfirmRebind = nil
	validated.Admission = nil
	validated.AdmissionSource = nil
	second, err := launch.Reconcile(validated)
	if err != nil {
		return launchCLIError(err)
	}
	if second.Plan == nil || second.SemanticDigest != first.SemanticDigest {
		return ActionRequiredError("launch plan changed while preparing the owner request; run --ask-owner again")
	}
	if second.AggregateCode != ExitSuccess {
		return ActionRequiredError("launch request has a non-trust refusal: %s", launchRequestRefusal(second))
	}

	amqPath, err := canonicalLaunchApprovalAMQ(request.AMQPath)
	if err != nil {
		return err
	}
	request.AMQPath = amqPath
	onLive := launch.OnLiveRefuse
	if len(request.OnLive) != 0 {
		onLive = launch.OnLiveKeep
	}
	question, err := launchTrustText(request, *second.Plan, second.SemanticDigest)
	if err != nil {
		return ActionRequiredError("render launch approval request: %v", err)
	}
	question = fmt.Sprintf("%s\nApproved execution policy: --session %s --on-live %s --trust-digest %s --json\n",
		question, request.Session, onLive, second.SemanticDigest)

	baseRoot := classifyRoot(sessionRoot)
	identity, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return err
	}
	store, err := board.NewStore(baseRoot, identity, request.HostIdentity)
	if err != nil {
		return err
	}
	requester, err := board.TeamLaunchRequester(store)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	actionID, err := newLaunchApprovalActionID(now)
	if err != nil {
		return err
	}
	launchRequest := board.TeamLaunchRequest{
		ProjectRoot: request.ProjectRoot,
		Session:     request.Session,
		OnLive:      onLive,
		TrustDigest: second.SemanticDigest,
		Question:    question,
		AMQPath:     amqPath,
	}
	payload, err := json.Marshal(launchRequest)
	if err != nil {
		return err
	}
	record, _, err := store.RequestTeamLaunch(board.AnswerRequest{
		Action:   board.ActionTeamLaunch,
		ActionID: actionID,
		Payload:  string(payload),
	}, requester, launchRequest, now.Add(thread.DefaultObligationMaxAge), now)
	if err != nil {
		return err
	}
	return writeStdout("%s\n", record.ActionID)
}

func launchRequestRefusal(result launch.ReconcileResult) string {
	reason := result.Reason
	if reason == "" {
		reason = "launch did not complete"
	}
	if result.Detail != "" {
		reason += ": " + result.Detail
	}
	if result.Remedy != "" {
		reason += "\n" + result.Remedy
	}
	return reason
}

func canonicalLaunchApprovalAMQ(path string) (string, error) {
	resolved := path
	if !filepath.IsAbs(resolved) {
		path, err := exec.LookPath(resolved)
		if err != nil {
			return "", fmt.Errorf("resolve AMQ executable for launch request: %w", err)
		}
		resolved = path
	}
	resolved, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		return "", fmt.Errorf("resolve AMQ executable for launch request: %w", err)
	}
	return resolved, nil
}

func newLaunchApprovalActionID(now time.Time) (string, error) {
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("A-%08x-%s", now.Unix()/60, hex.EncodeToString(suffix[:])), nil
}
