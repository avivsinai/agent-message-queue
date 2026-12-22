// Package adoption captures and verifies provider-native conversation proof.
package adoption

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteclaude "github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

const (
	claudeProofSchema = 1
	claudeProofLimit  = 64 << 10
	claudeProofLayer  = "claude-adoption"
	interactiveOwner  = "interactive"
	maxProofSources   = 512
)

type claudeSourceProof struct {
	Schema             int                      `json:"schema"`
	ConversationID     string                   `json:"conversation_id"`
	ConfigDirectory    string                   `json:"config_directory"`
	Kind               string                   `json:"registry_kind"`
	Holder             launch.HolderIdentity    `json:"holder"`
	Cwd                string                   `json:"cwd"`
	CwdIdentity        string                   `json:"cwd_identity"`
	Transcript         string                   `json:"transcript"`
	TranscriptIdentity string                   `json:"transcript_identity"`
	Identity           harnessidentity.Identity `json:"identity"`
}

// Capture's second registry read is a named fault-injection seam.
var claudeSessionOfProcess = remoteclaude.SessionOfProcess

// RecordClaudeSource records live interactive-source authority during an
// existing identity bind. It does not claim or launch the conversation.
func RecordClaudeSource(root *fsq.DeliveryRoot, identity harnessidentity.Identity, configDir, nativeID string, holder launch.HolderIdentity) error {
	if root == nil {
		return fmt.Errorf("native proof requires a pinned session root")
	}
	var err error
	configDir, _, err = canonicalDirectory(configDir)
	if err != nil {
		return fmt.Errorf("identify Claude config directory: %w", err)
	}
	owners, err := remoteclaude.FindSessionOwners(configDir, nativeID)
	if err != nil {
		return fmt.Errorf("read Claude native registry: %w", err)
	}
	if len(owners) != 1 || owners[0].Kind != interactiveOwner || owners[0].PID != holder.PID {
		return fmt.Errorf("expected one interactive Claude registry owner for this exact PID and conversation, found %d", len(owners))
	}
	if state, why := launch.InspectHolder(holder); state != launch.LeaseValid {
		return fmt.Errorf("native source is not a verified live holder: %s (%s)", state, why)
	}
	started, err := launch.ProcessStartTime(holder)
	if err != nil {
		return fmt.Errorf("source process start is unverified: %w", err)
	}
	session, err := claudeSessionOfProcess(configDir, holder.PID, started)
	if err != nil || session.ID != nativeID || session.Cwd != owners[0].Session.Cwd {
		return fmt.Errorf("claude registry owner changed during capture")
	}
	cwd, cwdIdentity, err := canonicalDirectory(session.Cwd)
	if err != nil {
		return fmt.Errorf("identify Claude source directory: %w", err)
	}
	if session.Transcript == "" {
		return fmt.Errorf("claude transcript is not yet a regular file")
	}
	transcriptIdentity, err := fsq.StableFileIdentity(session.Transcript)
	if err != nil {
		return fmt.Errorf("identify Claude transcript: %w", err)
	}
	identity.Root, err = canonicalRoot(identity.Root, root, identity.RootID)
	if err != nil {
		return fmt.Errorf("validate Claude source root: %w", err)
	}
	actualRootID, err := fsq.StableTreeIdentity(root.Base())
	if err != nil {
		return fmt.Errorf("identify source root: %w", err)
	}
	if !fsq.SamePersistedTreeIdentity(identity.RootID, actualRootID) {
		return fmt.Errorf("source root identity differs from the pinned root")
	}
	identity.BaseRoot, err = canonicalPath(identity.BaseRoot)
	if err != nil {
		return fmt.Errorf("validate Claude source base root: %w", err)
	}
	baseRootID, err := fsq.StableTreeIdentity(identity.BaseRoot)
	if err != nil {
		return fmt.Errorf("identify Claude source base root: %w", err)
	}
	if !fsq.SamePersistedTreeIdentity(identity.BaseRootID, baseRootID) {
		return fmt.Errorf("source base-root identity differs from its directory")
	}
	if err := validateProofName(nativeID); err != nil {
		return err
	}
	proof := claudeSourceProof{
		Schema: claudeProofSchema, ConversationID: nativeID, ConfigDirectory: configDir,
		Kind: owners[0].Kind, Holder: holder, Cwd: cwd, CwdIdentity: cwdIdentity,
		Transcript: session.Transcript, TranscriptIdentity: transcriptIdentity, Identity: identity,
	}
	data, err := json.Marshal(proof)
	if err != nil {
		return err
	}
	directory, err := openClaudeProofDirectory(root, identity.Me, true)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	_, err = directory.WriteFileAtomic(".", nativeID+".json", append(data, '\n'), 0o600)
	return err
}

func canonicalRoot(recorded string, root *fsq.DeliveryRoot, rootID string) (string, error) {
	resolved, _, err := canonicalDirectory(recorded)
	if err != nil {
		return "", err
	}
	selected, selectedID, err := canonicalDirectory(root.Base())
	if err != nil {
		return "", err
	}
	if resolved != selected || !fsq.SamePersistedTreeIdentity(rootID, selectedID) {
		return "", fmt.Errorf("source root does not match selected root")
	}
	return resolved, nil
}

func canonicalPath(path string) (string, error) {
	canonical, _, err := canonicalDirectory(path)
	return canonical, err
}

func canonicalDirectory(path string) (string, string, error) {
	if !filepath.IsAbs(path) || strings.IndexByte(path, 0) >= 0 {
		return "", "", fmt.Errorf("directory is not an absolute path")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", "", err
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", "", fmt.Errorf("provider path is not a directory")
	}
	identity, err := fsq.StableTreeIdentity(resolved)
	if err != nil {
		return "", "", err
	}
	return filepath.Clean(resolved), identity, nil
}

func validateProofName(nativeID string) error {
	if strings.TrimSpace(nativeID) != nativeID || nativeID == "" || filepath.Base(nativeID) != nativeID || strings.ContainsAny(nativeID, "/\\\x00") {
		return fmt.Errorf("invalid native conversation identifier")
	}
	return nil
}

func proofChild(root *fsq.DeliveryRoot, name string, create bool) (*fsq.DeliveryRoot, error) {
	if create {
		return root.OpenOrCreateDirectChild(name, 0o700)
	}
	return root.OpenDirectChild(name)
}

func openClaudeProofDirectory(root *fsq.DeliveryRoot, sourceSeat string, create bool) (*fsq.DeliveryRoot, error) {
	if err := fsq.ValidateHandle(sourceSeat); err != nil {
		return nil, err
	}
	current, err := proofChild(root, "agents", create)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{sourceSeat, "extensions", claudeProofLayer} {
		var next *fsq.DeliveryRoot
		next, err = proofChild(current, name, create)
		_ = current.Close()
		if err != nil {
			return nil, err
		}
		current = next
	}
	return current, nil
}

func readClaudeSourceProof(root *fsq.DeliveryRoot, nativeID string) (claudeSourceProof, error) {
	var empty claudeSourceProof
	if root == nil {
		return empty, refuse(launch.NativeAdoptionSourceUnverified, errors.New("missing pinned session root"))
	}
	if err := validateProofName(nativeID); err != nil {
		return empty, refuse(launch.NativeAdoptionInvalidID, err)
	}
	agents, err := proofChild(root, "agents", false)
	if errors.Is(err, os.ErrNotExist) {
		return empty, refuse(launch.NativeAdoptionSourceUnverified, errors.New("no live-captured source proof; bind the source while it runs with amq coop join for the selected session"))
	}
	if err != nil {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	defer func() { _ = agents.Close() }()
	entries, err := agents.ReadDir(".")
	if err != nil {
		return empty, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	var selected *claudeSourceProof
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if len(entries) > maxProofSources {
			return empty, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("too many source seats to inspect"))
		}
		proof, err := readOneClaudeSourceProof(root, entry.Name(), nativeID)
		if err != nil {
			return empty, err
		}
		if proof == nil {
			continue
		}
		if selected != nil {
			return empty, refuse(launch.NativeAdoptionSourceUnverified, errors.New("more than one source proof names this native conversation"))
		}
		selected = proof
	}
	if selected == nil {
		return empty, refuse(launch.NativeAdoptionSourceUnverified, errors.New("no live-captured source proof; bind the source while it runs with amq coop join for the selected session"))
	}
	if err := selected.validate(root, nativeID); err != nil {
		return empty, err
	}
	return *selected, nil
}

func readOneClaudeSourceProof(root *fsq.DeliveryRoot, sourceSeat, nativeID string) (*claudeSourceProof, error) {
	if err := fsq.ValidateHandle(sourceSeat); err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	directory, err := openClaudeProofDirectory(root, sourceSeat, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	defer func() { _ = directory.Close() }()
	raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(directory.Base(), nativeID+".json"), claudeProofLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, err)
	}
	var proof claudeSourceProof
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&proof); err != nil {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, fmt.Errorf("decode source proof: %w", err))
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source proof has trailing data"))
	}
	if proof.Schema != claudeProofSchema || proof.ConversationID != nativeID || proof.Identity.Me != sourceSeat {
		return nil, refuse(launch.NativeAdoptionSourceUnreadable, errors.New("source proof schema, native ID or source seat is invalid"))
	}
	return &proof, nil
}
