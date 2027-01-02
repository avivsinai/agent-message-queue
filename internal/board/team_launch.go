package board

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const ActionTeamLaunch = "team.launch"

// TeamLaunchRequest is the complete public launch subject. Question is the
// exact trust text shown by an owner-terminal launch, including every seat
// command and live-seat choice. Payload carries no private launch plan.
type TeamLaunchRequest struct {
	ProjectRoot string `json:"project_root"`
	Session     string `json:"session"`
	OnLive      string `json:"on_live"`
	TrustDigest string `json:"trust_digest"`
	Question    string `json:"question"`
	AMQPath     string `json:"amq_path"`
}

// TeamLaunchRequester authenticates the requester's existing session pins.
// A request is routing evidence only; it is never owner approval.
func TeamLaunchRequester(store Store) (TeamRequester, error) {
	requester := TeamRequester{Handle: os.Getenv(sessionpin.EnvMe), Session: os.Getenv(sessionpin.EnvSession),
		Root: os.Getenv(sessionpin.EnvRoot), RootID: os.Getenv(sessionpin.EnvRootID)}
	if requester == (TeamRequester{}) {
		return TeamRequester{Handle: thread.HumanHandle, Root: store.BaseRoot, RootID: store.BaseRootID}, nil
	}
	handle, err := route.NormalizeHandle(requester.Handle)
	if err != nil || handle != requester.Handle || handle == thread.HumanHandle {
		return TeamRequester{}, exitcode.ContextMismatchError("team launch requests require a canonical, non-owner AM_ME pin")
	}
	walker := route.Walker{}
	requester.Root = walker.ResolveRoot(requester.Root)
	base := walker.ResolveRoot(store.BaseRoot)
	inBase := walker.SameTreeIdentity(requester.Root, base)
	inSession := walker.SameTreeIdentity(filepath.Dir(requester.Root), base)
	if !inBase && !inSession || inBase && requester.Session != "" || inSession && requester.Session != filepath.Base(requester.Root) {
		return TeamRequester{}, exitcode.ContextMismatchError("team launch requester AM_ROOT and AM_SESSION do not name this board's base or direct child session")
	}
	live, err := fsq.StableTreeIdentity(requester.Root)
	if err != nil || !fsq.SamePersistedTreeIdentity(requester.RootID, live) {
		return TeamRequester{}, exitcode.ContextMismatchError("team launch requester AM_ROOT_ID does not match AM_ROOT")
	}
	return requester, nil
}

func decodeTeamLaunchRequest(raw string) (TeamLaunchRequest, error) {
	var request TeamLaunchRequest
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return TeamLaunchRequest{}, errors.New("invalid team launch request payload")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return TeamLaunchRequest{}, errors.New("invalid team launch request payload")
	}
	return request, nil
}

func validTeamLaunchRequest(request TeamLaunchRequest) bool {
	return filepath.IsAbs(request.ProjectRoot) && validHandle(request.Session) &&
		(request.OnLive == launch.OnLiveRefuse || request.OnLive == launch.OnLiveKeep) &&
		launch.ValidTrustDigest(request.TrustDigest) && strings.TrimSpace(request.Question) != "" && filepath.IsAbs(request.AMQPath)
}

func teamLaunchFingerprint(q AnswerRequest) (string, error) {
	if q.Action != ActionTeamLaunch || (q.Item == "") != (q.Option == "") || q.Item != "" && (q.Item != q.ActionID || q.Option != TeamRequestApprove && q.Option != TeamRequestDecline) ||
		q.Text != "" || q.Session != "" || q.Handle != "" || q.Kind != "" || q.Generation != "" || q.Model != "" || q.CurrentModel != "" ||
		q.Reason != "" || q.Disposition != "" || q.PR != "" || len(q.Context) != 0 || len(q.Labels) != 0 || !validOwnerActionID(q.ActionID) {
		return "", errors.New("invalid team.launch action")
	}
	request, err := decodeTeamLaunchRequest(q.Payload)
	if err != nil || !validTeamLaunchRequest(request) {
		return "", errors.New("invalid team launch request")
	}
	canonical, err := json.Marshal(struct {
		Version int
		Action  string
		Request TeamLaunchRequest
	}{ownerActionRecordVersion, q.Action, request})
	if err != nil {
		return "", fmt.Errorf("encode team launch fingerprint: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

// RequestTeamLaunch saves an exact launch request without starting seats or
// saving trust. Only an identical requester and request reuse an open card.
func (s Store) RequestTeamLaunch(q AnswerRequest, requester TeamRequester, request TeamLaunchRequest, expiresAt, now time.Time) (record OwnerActionRecord, created bool, err error) {
	if err := fsq.MkdirAllSynced(filepath.Join(s.Dir, "owner-actions"), s.BaseRoot); err != nil {
		return OwnerActionRecord{}, false, err
	}
	err = lock.WithExclusiveFileLock(filepath.Join(s.Dir, "owner-actions.lock"), func() error {
		record, created, err = s.requestTeamLaunch(q, requester, request, expiresAt, now)
		return err
	})
	return record, created, err
}

func (s Store) requestTeamLaunch(q AnswerRequest, requester TeamRequester, request TeamLaunchRequest, expiresAt, now time.Time) (OwnerActionRecord, bool, error) {
	if requester.Handle == "" || requester.Root == "" || requester.RootID == "" || !expiresAt.After(now) || !validTeamLaunchRequest(request) {
		return OwnerActionRecord{}, false, errors.New("invalid team launch request")
	}
	decoded, err := decodeTeamLaunchRequest(q.Payload)
	if err != nil || decoded != request {
		return OwnerActionRecord{}, false, errors.New("team launch payload does not match its request")
	}
	fingerprint, err := teamLaunchFingerprint(q)
	if err != nil {
		return OwnerActionRecord{}, false, err
	}
	entries, readErr := os.ReadDir(filepath.Join(s.Dir, "owner-actions"))
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return OwnerActionRecord{}, false, readErr
	}
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if entry.IsDir() || !ok || !validOwnerActionID(id) {
			continue
		}
		record, found, err := s.readOwnerAction(id)
		if err != nil {
			return OwnerActionRecord{}, false, err
		}
		if !found || record.TeamRequest == nil || record.TeamRequest.Launch == nil || record.Terminal || record.State != OwnerActionPending ||
			record.TeamRequest.Requester != requester {
			continue
		}
		saved := *record.TeamRequest.Launch
		savedFingerprint, fingerprintErr := teamLaunchFingerprint(AnswerRequest{Action: ActionTeamLaunch, ActionID: record.ActionID, Payload: string(record.Payload)})
		if fingerprintErr != nil || record.Fingerprint != savedFingerprint {
			continue
		}
		saved.Question = ""
		candidate := request
		candidate.Question = ""
		if saved != candidate || record.TeamRequest.PlanDigest != request.TrustDigest {
			continue
		}
		if record.TeamRequest.ExpiresAt.IsZero() {
			return OwnerActionRecord{}, false, errors.New("team launch request has invalid metadata")
		}
		if record.TeamRequest.ExpiresAt.After(now) {
			return record, false, nil
		}
	}
	if record, found, err := s.LookupOwnerAction(q); err != nil || found {
		return record, false, err
	}
	payload := json.RawMessage(q.Payload)
	record := OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: q.ActionID, Fingerprint: fingerprint, State: OwnerActionPending,
		Payload: payload, TeamRequest: &TeamRequest{Requester: requester, Launch: &request, PlanDigest: request.TrustDigest, ExpiresAt: expiresAt.UTC()}}
	if err := s.writeOwnerAction(record); err != nil {
		return OwnerActionRecord{}, false, fmt.Errorf("save team launch request: %w", err)
	}
	return record, true, nil
}

// TeamLaunchReplay returns only a committed result. It never reserves,
// executes, signs, or sends another requester notice.
func (s Store) TeamLaunchReplay(q AnswerRequest, record OwnerActionRecord) AnswerResult {
	request := record.TeamRequest
	if q.Action != ActionTeamLaunch || record.ActionID != q.ActionID || request == nil || request.Launch == nil || !record.Terminal ||
		(q.Option != TeamRequestApprove && q.Option != TeamRequestDecline) ||
		subtle.ConstantTimeCompare([]byte(q.Expect), []byte(request.PlanDigest)) != 1 {
		return AnswerResult{}
	}
	result := record.Result
	if result.ID == "" {
		result.ID, result.Thread, result.Recipient = request.NoticeID, request.NoticeThread, request.Requester.Handle
	}
	result.ActionID = record.ActionID
	result.Session = request.Launch.Session
	result.Replayed = true
	return result
}

// TeamLaunchSignoffDigest binds the passkey to the saved request, exact plan
// digest, and this decision. The browser supplies no launch fields.
func (s Store) TeamLaunchSignoffDigest(q AnswerRequest, rootID string, now time.Time) (string, error) {
	if q.Action != ActionTeamLaunch || !validOwnerActionID(q.ActionID) || q.Item != q.ActionID ||
		(q.Option != TeamRequestApprove && q.Option != TeamRequestDecline) || q.Text != "" || q.Payload != "" || q.Session != "" || q.Handle != "" ||
		q.Kind != "" || q.Generation != "" || q.Model != "" || q.CurrentModel != "" || q.Reason != "" || q.Disposition != "" || q.PR != "" ||
		len(q.Context) != 0 || len(q.Labels) != 0 || !validSHA256Digest(q.Expect) || rootID == "" {
		return "", errors.New("invalid team launch approval")
	}
	record, found, err := s.ReadOwnerAction(q.ActionID)
	if err != nil {
		return "", errors.New("team launch request is unavailable")
	}
	if !found || record.TeamRequest == nil || record.TeamRequest.Launch == nil {
		return "", ErrQuestionClosed
	}
	if record.Terminal || record.State != OwnerActionPending || !now.IsZero() && !record.TeamRequest.ExpiresAt.After(now) {
		return "", ErrQuestionClosed
	}
	request := *record.TeamRequest.Launch
	if subtle.ConstantTimeCompare([]byte(q.Expect), []byte(request.TrustDigest)) != 1 {
		return "", errors.New("team launch plan changed; reload the request")
	}
	canonical, err := json.Marshal(struct {
		Version    string
		ActionID   string
		Decision   string
		Request    TeamLaunchRequest
		PlanDigest string
	}{"amq-team-launch-signoff-v1", q.ActionID, q.Option, request, request.TrustDigest})
	if err != nil {
		return "", errors.New("team launch approval could not be encoded")
	}
	return signoffRootDigest(rootID, canonical), nil
}
