package adoption

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteclaude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

type claudeInspector struct {
	configDir     func() (string, error)
	inspectHolder func(launch.HolderIdentity) (launch.LeaseState, string)
	inspectPane   func(context.Context, *fsq.DeliveryRoot, launch.ExecutionTicket) (*launch.TmuxSeatProcess, error)
}

// NewClaude supplies the provider inspector for the ordinary launch CLI.
func NewClaude() launch.NativeConversationInspector { return &claudeInspector{} }

func (i *claudeInspector) InspectNativeConversation(ctx context.Context, request launch.NativeConversationInspection) error {
	if request.Conversation.Provider != launch.ClaudeProvider {
		return refuse(launch.NativeAdoptionUnsupported, fmt.Errorf("provider %q is not Claude", request.Conversation.Provider))
	}
	if request.Root == nil || request.Handle == "" || request.ProjectRoot == "" || request.LaunchNonce == "" {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("source inspection requires a pinned root, handle, project and generation"))
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, err)
	}
	for _, key := range []string{"HOME", "CLAUDE_CONFIG_DIR"} {
		if _, present := request.EnvOverlay[key]; present {
			return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("seat environment %s changes Claude conversation storage; remove it for native adoption", key))
		}
	}
	proof, err := readClaudeSourceProof(request.Root, request.Conversation.ID)
	if err != nil {
		return err
	}
	configDir, _, err := targetClaudeDirectory(i.configDir)
	if err != nil {
		return err
	}
	if proof.ConfigDirectory != configDir {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("source Claude config directory differs from the declaration"))
	}
	if err := i.verifyExited(proof.Holder); err != nil {
		return err
	}
	pane, err := i.verifyOwnedPane(ctx, request)
	if err != nil {
		return err
	}
	owners, err := remoteclaude.FindSessionOwners(configDir, proof.ConversationID)
	if err != nil {
		return refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("read current Claude registry holders: %w", err))
	}
	selfOwned := pane != nil && len(owners) == 1 && owners[0].Kind == proof.Kind &&
		launch.ProcessRunsUnder(owners[0].PID, pane.PaneProcess)
	if len(owners) != 0 && !selfOwned {
		return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("%d current registry entries claim the native conversation; verify whether the source or another holder is live", len(owners)))
	}
	if err := matchClaudeDirectory(proof.Cwd, request); err != nil {
		return err
	}
	if !filepath.IsAbs(proof.Transcript) || filepath.Clean(proof.Transcript) != proof.Transcript || filepath.Base(proof.Transcript) != proof.ConversationID+".jsonl" {
		return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source transcript path is not the exact native conversation"))
	}
	identity, err := fsq.StableFileIdentity(proof.Transcript)
	if err != nil || identity != proof.TranscriptIdentity {
		return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source transcript identity differs from the live capture"))
	}
	return verifyClaudeCompletion(ctx, proof.Transcript, proof.TranscriptIdentity, proof.Cwd, request)
}

func (i *claudeInspector) verifyOwnedPane(ctx context.Context, request launch.NativeConversationInspection) (*launch.TmuxSeatProcess, error) {
	ticket, err := launch.LoadExecutionTicket(request.Root, request.Handle)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("read execution evidence: %w", err))
	}
	if ticket.TmuxPane == nil {
		return nil, nil
	}
	if ticket.Handle != request.Handle || ticket.LaunchNonce != request.LaunchNonce ||
		ticket.Provider != request.Conversation.Provider || ticket.ConversationID != request.Conversation.ID {
		return nil, refuse(launch.NativeAdoptionSourceUnverified, errors.New("execution evidence does not match this native conversation"))
	}
	inspect := i.inspectPane
	if inspect == nil {
		inspect = launch.InspectOwnedTmuxPane
	}
	pane, err := inspect(ctx, request.Root, ticket)
	if err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("verify marked pane: %w", err))
	}
	if pane != nil && *pane != *ticket.TmuxPane {
		return nil, refuse(launch.NativeAdoptionSourceUnverified, errors.New("live pane and execution anchors differ"))
	}
	return pane, nil
}

func (i *claudeInspector) verifyExited(holder launch.HolderIdentity) error {
	check := i.inspectHolder
	if check == nil {
		check = launch.InspectHolder
	}
	state, reason := check(holder)
	if state != launch.LeaseStale {
		return refuse(launch.NativeAdoptionSourceUnverified, fmt.Errorf("source process is not proven exited: state=%s (%s)", state, reason))
	}
	return nil
}

func (p claudeSourceProof) validate(root *fsq.DeliveryRoot, nativeID string) error {
	if p.Kind != interactiveOwner || p.Holder.PID <= 0 || strings.TrimSpace(p.Holder.ProcessStart) == "" {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("saved source has incomplete process or registry evidence"))
	}
	if _, err := launch.ProcessStartTime(p.Holder); err != nil {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("saved process start cannot be verified"))
	}
	if p.ConversationID != nativeID || strings.TrimSpace(p.Identity.Me) == "" || strings.TrimSpace(p.Identity.RootID) == "" ||
		strings.TrimSpace(p.Identity.BaseRootID) == "" || strings.TrimSpace(p.Identity.Session) == "" {
		return refuse(launch.NativeAdoptionSourceUnverified, errors.New("saved source identity is incomplete"))
	}
	canonical, err := canonicalRoot(p.Identity.Root, root, p.Identity.RootID)
	if err != nil || canonical != p.Identity.Root {
		return refuse(launch.NativeAdoptionOtherOwner, errors.New("source proof path or root identity differs from the selected session root"))
	}
	baseRoot, baseRootID, err := canonicalDirectory(p.Identity.BaseRoot)
	if err != nil || baseRoot != p.Identity.BaseRoot || !fsq.SamePersistedTreeIdentity(p.Identity.BaseRootID, baseRootID) {
		return refuse(launch.NativeAdoptionOtherOwner, errors.New("source proof has a different base-root identity"))
	}
	actualCwd, actualIdentity, err := canonicalDirectory(p.Cwd)
	if err != nil || actualCwd != p.Cwd || actualIdentity != p.CwdIdentity {
		return refuse(launch.NativeAdoptionCwdMismatch, errors.New("source working directory changed after live capture"))
	}
	configDir, _, err := canonicalDirectory(p.ConfigDirectory)
	if err != nil || configDir != p.ConfigDirectory {
		return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("saved provider configuration directory is unreadable or noncanonical"))
	}
	if proofIdentity, err := fsq.StableFileIdentity(p.Transcript); err != nil || proofIdentity != p.TranscriptIdentity {
		return refuse(launch.NativeAdoptionSourceUnreadable, errors.New("saved transcript identity cannot be verified"))
	}
	return nil
}

func sameDirectory(actual, target, targetIdentity string) (string, string, error) {
	actualPath, actualIdentity, err := canonicalDirectory(actual)
	if err != nil {
		return "", "", err
	}
	targetPath, actualTargetIdentity, err := canonicalDirectory(target)
	if err != nil {
		return "", "", err
	}
	if actualPath != targetPath || actualIdentity != targetIdentity || actualTargetIdentity != targetIdentity {
		return actualPath, actualIdentity, errors.New("directory identity differs")
	}
	return actualPath, actualIdentity, nil
}

func matchClaudeDirectory(sourceCwd string, request launch.NativeConversationInspection) error {
	canonical, identity, err := canonicalDirectory(sourceCwd)
	if err != nil {
		return refuse(launch.NativeAdoptionCwdMismatch, err)
	}
	if canonical != request.Cwd || identity != request.CwdIdentity {
		return refuse(launch.NativeAdoptionCwdMismatch, fmt.Errorf("native cwd %s does not match the declared working directory", canonical))
	}
	return nil
}

func targetClaudeDirectory(resolve func() (string, error)) (string, string, error) {
	if resolve == nil {
		resolve = harness.UserClaudeConfigDir
	}
	path, err := resolve()
	if err != nil {
		return "", "", refuse(launch.NativeConfigInvalid, fmt.Errorf("resolve target Claude directory: %w", err))
	}
	if !filepath.IsAbs(path) {
		return "", "", refuse(launch.NativeConfigInvalid, errors.New("target Claude directory is not absolute"))
	}
	canonical, identity, err := canonicalDirectory(path)
	if err != nil {
		return "", "", refuse(launch.NativeConfigInvalid, fmt.Errorf("target Claude directory: %w", err))
	}
	return canonical, identity, nil
}

func refuse(code string, cause error) error {
	return launch.NewNativeConversationRefusal(code, cause)
}
