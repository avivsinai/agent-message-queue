package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"sync"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const (
	teamNewBrowserPreviewTTL       = 15 * time.Minute
	teamNewBrowserFutureSkew       = time.Minute
	teamNewBrowserPasskeyRefusal   = "team creation requires a passkey"
	teamNewBrowserExpiredRefusal   = "team creation confirmation expired; preview again"
	teamNewBrowserChangedRefusal   = "team creation confirmation is no longer valid; preview again"
	teamNewBrowserUnsafeDisplayRef = "team creation preview contains unsafe display characters"
)

type teamNewBrowserPreview struct {
	Version            int                  `json:"version"`
	ActionID           string               `json:"action_id"`
	Request            string               `json:"request"`
	PreviewedAt        string               `json:"previewed_at"`
	ExpiresAt          string               `json:"expires_at"`
	ConfirmationDigest string               `json:"confirmation_digest"`
	ProjectRoot        string               `json:"project_root"`
	Launcher           string               `json:"launcher"`
	Outcome            string               `json:"outcome"`
	Reason             string               `json:"reason,omitempty"`
	TrustToken         string               `json:"trust_token"`
	TrustQuestion      string               `json:"trust_question,omitempty"`
	TrustRequired      bool                 `json:"trust_required"`
	PasskeyRequired    bool                 `json:"passkey_required"`
	Seats              []teamNewSeatPreview `json:"seats"`
}

type teamNewBrowserConfirmation struct {
	Version            int    `json:"version"`
	ActionID           string `json:"action_id"`
	PreviewedAt        string `json:"previewed_at"`
	MissionFingerprint string `json:"mission_fingerprint"`
	TrustToken         string `json:"trust_token"`
}

type teamNewBrowserAuthority struct {
	secretOnce sync.Once
	secretKey  []byte
	secretErr  error
	random     func([]byte) (int, error)

	prepareDetailed teamNewDetailedPrepareFunc
	apply           func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error)
}

func (authority *teamNewBrowserAuthority) secret() ([]byte, error) {
	authority.secretOnce.Do(func() {
		authority.secretKey = make([]byte, 32)
		random := authority.random
		if random == nil {
			random = rand.Read
		}
		n, err := random(authority.secretKey)
		if err == nil && n != len(authority.secretKey) {
			err = io.ErrUnexpectedEOF
		}
		authority.secretErr = err
	})
	if authority.secretErr != nil {
		return nil, errors.New("team creation confirmation is unavailable")
	}
	return authority.secretKey, nil
}

func (authority *teamNewBrowserAuthority) prepare() teamNewDetailedPrepareFunc {
	if authority.prepareDetailed != nil {
		return authority.prepareDetailed
	}
	return launchapi.PrepareDetailed
}

func (authority *teamNewBrowserAuthority) applyLaunch() func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
	if authority.apply != nil {
		return authority.apply
	}
	return launchapi.Apply
}

func (authority *teamNewBrowserAuthority) confirmationDigest(confirmation teamNewBrowserConfirmation) (string, error) {
	key, err := authority.secret()
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(confirmation)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil)), nil
}

func teamNewBrowserDisplaySafe(value string, allowNewline bool) bool {
	for _, r := range value {
		if unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && (!allowNewline || r != '\n') {
			return false
		}
	}
	return true
}

func teamNewBrowserPreviewDisplaySafe(preview teamNewPreview) bool {
	if !teamNewBrowserDisplaySafe(preview.Request.Mission, true) {
		return false
	}
	values := []string{preview.Request.Name, preview.Request.Repository, preview.Request.Launcher,
		preview.ProjectRoot, preview.Launcher, preview.Outcome, preview.Reason}
	for _, seat := range preview.Seats {
		values = append(values, seat.Type, seat.Handle, seat.Harness, seat.Model, seat.Executable, seat.Cwd, seat.Worktree,
			seat.ExecutableIdentity, seat.Wrapper, seat.WrapperIdentity, seat.ApprovalReviewer, seat.TerminalOnlyReason)
		values = append(values, seat.Argv...)
		values = append(values, seat.EnvOverlayKeys...)
		values = append(values, seat.BypassArgs...)
	}
	for _, value := range values {
		if !teamNewBrowserDisplaySafe(value, false) {
			return false
		}
	}
	for _, seat := range preview.Seats {
		if !filepath.IsAbs(seat.Executable) || len(seat.Argv) == 0 {
			return false
		}
	}
	return true
}

func (authority *teamNewBrowserAuthority) buildPreview(ctx context.Context, store board.Store, env board.Env, state board.Snapshot,
	request board.TeamCreateRequest, actionID string, previewedAt time.Time) (teamNewBrowserPreview, teamNewPreview, error) {
	cfg, warnings := loadConfig(env.Dir)
	if len(warnings) != 0 {
		return teamNewBrowserPreview{}, teamNewPreview{}, errors.New("board configuration could not be read")
	}
	repository, err := teamNewRepository(env.Dir, request.Repository, cfg.Board.TeamRoots)
	if err != nil {
		return teamNewBrowserPreview{}, teamNewPreview{}, err
	}
	created, err := previewTeamCreate(ctx, store, env, state, cfg, request, repository, actionID, authority.prepare())
	if err != nil {
		return teamNewBrowserPreview{}, teamNewPreview{}, err
	}
	for _, action := range created.Prepared.RequiredActions {
		if action.Kind != launchapi.RequiredActionTrustConfirmation {
			return teamNewBrowserPreview{}, teamNewPreview{}, errors.New("launch preparation requires a terminal decision")
		}
	}
	if !teamNewBrowserPreviewDisplaySafe(created) {
		return teamNewBrowserPreview{}, teamNewPreview{}, errors.New(teamNewBrowserUnsafeDisplayRef)
	}
	rawRequest, err := json.Marshal(created.Request)
	if err != nil {
		return teamNewBrowserPreview{}, teamNewPreview{}, err
	}
	previewedAt = previewedAt.UTC()
	mission := sha256.Sum256([]byte(created.Request.Mission))
	confirmation := teamNewBrowserConfirmation{Version: 1, ActionID: actionID, PreviewedAt: previewedAt.Format(time.RFC3339Nano),
		MissionFingerprint: "sha256:" + hex.EncodeToString(mission[:]), TrustToken: created.TrustToken}
	digest, err := authority.confirmationDigest(confirmation)
	if err != nil {
		return teamNewBrowserPreview{}, teamNewPreview{}, err
	}
	preview := teamNewBrowserPreview{Version: 1, ActionID: actionID, Request: string(rawRequest),
		PreviewedAt: confirmation.PreviewedAt, ExpiresAt: previewedAt.Add(teamNewBrowserPreviewTTL).Format(time.RFC3339Nano),
		ConfirmationDigest: digest, ProjectRoot: created.ProjectRoot, Launcher: created.Launcher, Outcome: created.Outcome,
		Reason: created.Reason, TrustToken: created.TrustToken,
		TrustRequired: slices.ContainsFunc(created.Prepared.RequiredActions, func(action launchapi.RequiredActionV1) bool {
			return action.Kind == launchapi.RequiredActionTrustConfirmation
		}),
		PasskeyRequired: created.Expected.TrustRequired, Seats: created.Seats}
	if preview.PasskeyRequired {
		preview.TrustQuestion = "Create this team only with the exact prepared commands and approval behavior shown. Any change requires a new preview."
	}
	return preview, created, nil
}

func (authority *teamNewBrowserAuthority) preview(ctx context.Context, store board.Store, env board.Env, state board.Snapshot,
	q board.AnswerRequest) board.AnswerResult {
	request, err := board.DecodeTeamCreatePayload(q.Payload)
	if q.Action != board.ActionTeamCreatePreview || err != nil || request.SchemaVersion != 2 {
		return board.AnswerResult{Reason: "invalid browser team creation preview"}
	}
	if err := board.ValidateBrowserTeamCreateRequest(request); err != nil {
		return board.AnswerResult{Reason: err.Error()}
	}
	actionID, err := newBoardActionID(env.Now())
	if err != nil {
		return board.AnswerResult{Reason: "team creation preview is unavailable"}
	}
	preview, _, err := authority.buildPreview(ctx, store, env, state, request, actionID, env.Now())
	if err != nil {
		return board.AnswerResult{ActionID: actionID, Reason: err.Error()}
	}
	raw, err := json.Marshal(preview)
	if err != nil {
		return board.AnswerResult{ActionID: actionID, Reason: "team creation preview could not be encoded"}
	}
	return board.AnswerResult{ActionID: actionID, Session: request.Name, OK: true, Payload: raw, PasskeyRequired: preview.PasskeyRequired}
}

func (authority *teamNewBrowserAuthority) previewWithSnapshot(ctx context.Context, store board.Store, env board.Env,
	q board.AnswerRequest) board.AnswerResult {
	if result, done := ownerAnswerPreflight(store, env, q); done {
		return result
	}
	var result board.AnswerResult
	err := store.WithAnswerSnapshot(ctx, func(state board.Snapshot) {
		if err := q.CheckSignoffGuard(ctx); err != nil {
			result = board.AnswerResult{Reason: err.Error()}
			result.MarkOwnerIdentityRefusal()
			return
		}
		result = authority.preview(ctx, store, env, state, q)
	})
	if err != nil {
		return board.AnswerResult{Reason: "the published board or action lock is unavailable"}
	}
	return result
}

func teamNewBrowserConfirmationTime(start board.TeamCreateBrowserStart, now time.Time) (time.Time, error) {
	previewedAt, err := time.Parse(time.RFC3339Nano, start.PreviewedAt)
	if err != nil || now.Before(previewedAt.Add(-teamNewBrowserFutureSkew)) {
		return time.Time{}, errors.New(teamNewBrowserChangedRefusal)
	}
	if now.After(previewedAt.Add(teamNewBrowserPreviewTTL)) {
		return time.Time{}, errors.New(teamNewBrowserExpiredRefusal)
	}
	return previewedAt, nil
}

func (authority *teamNewBrowserAuthority) verifyConfirmationDigest(start board.TeamCreateBrowserStart,
	request board.TeamCreateRequest, trustToken string) error {
	mission := sha256.Sum256([]byte(request.Mission))
	expectedDigest, err := authority.confirmationDigest(teamNewBrowserConfirmation{Version: 1, ActionID: start.ActionID,
		PreviewedAt: start.PreviewedAt, MissionFingerprint: "sha256:" + hex.EncodeToString(mission[:]), TrustToken: trustToken})
	providedDigest, decodeErr := hex.DecodeString(start.ConfirmationDigest)
	expectedRaw, expectedDecodeErr := hex.DecodeString(expectedDigest)
	if err != nil || decodeErr != nil || expectedDecodeErr != nil || subtle.ConstantTimeCompare(expectedRaw, providedDigest) != 1 {
		return errors.New(teamNewBrowserChangedRefusal)
	}
	return nil
}

func (authority *teamNewBrowserAuthority) start(ctx context.Context, store board.Store, env board.Env, state board.Snapshot,
	q board.AnswerRequest) board.AnswerResult {
	start, err := board.DecodeTeamCreateBrowserStartPayload(q.Payload)
	if q.Action != board.ActionTeamCreate || err != nil || q.ActionID != start.ActionID {
		return board.AnswerResult{ActionID: q.ActionID, Reason: "invalid browser team creation"}
	}
	request, err := board.DecodeTeamCreatePayload(start.Request)
	if err != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: teamNewBrowserChangedRefusal}
	}
	if err := board.ValidateBrowserTeamCreateRequest(request); err != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: err.Error()}
	}
	q.Payload = start.Request
	saved, found, lookupErr := store.LookupOwnerAction(q)
	if errors.Is(lookupErr, board.ErrOwnerActionConflict) {
		return board.AnswerResult{ActionID: q.ActionID, Reason: "action id already names another request"}
	}
	if lookupErr != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: "the saved team action is unavailable"}
	}
	if found {
		if replay, ok := teamReplay(saved, request); ok {
			return replay
		}
		// A launch-prepared action has a pending choice; continue to
		// submitTeamNewActionWithApply to process it.
		if saved.State != teamLaunchPrepared {
			reason := saved.Result.Reason
			if reason == "" {
				reason = "a prior team mutation did not have a confirmed outcome; inspect its exact records before retrying"
			}
			result := teamIndeterminate(saved.Result, store, request, saved.State, reason, nil)
			result.ActionID, result.Session, result.Replayed = saved.ActionID, request.Name, true
			return result
		}
	}
	// A pending signed Start continues through the exact prepared preview.
	// The answer's action ID and choice are part of the saved request, not
	// a new Start; submitTeamCreate resumes only its prepared state.
	previewedAt, err := teamNewBrowserConfirmationTime(start, env.Now())
	if err != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: err.Error()}
	}
	_, created, err := authority.buildPreview(ctx, store, env, state, request, start.ActionID, previewedAt)
	if err != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: teamNewBrowserChangedRefusal, LogCause: teamCreateLogCause(err, teamNewBrowserChangedRefusal)}
	}
	if err := authority.verifyConfirmationDigest(start, request, created.TrustToken); err != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: err.Error()}
	}
	created.browserConfirmationDigest = start.ConfirmationDigest
	return submitTeamNewActionWithApply(ctx, store, env, created, q, authority.applyLaunch())
}

func (authority *teamNewBrowserAuthority) startWithProof(ctx context.Context, store board.Store, env board.Env,
	q board.AnswerRequest) board.AnswerResult {
	if result, done := ownerAnswerPreflight(store, env, q); done {
		return result
	}
	state, err := store.ReadContext(ctx)
	if err != nil {
		return board.AnswerResult{ActionID: q.ActionID, Reason: "the published board is unavailable"}
	}
	return authority.start(ctx, store, env, state, q)
}

// signoffDigest verifies a fresh confirmation before the signoff route issues
// a Start-time challenge. It performs no reservation or other owner mutation.
func (authority *teamNewBrowserAuthority) signoffDigest(ctx context.Context, store board.Store, env board.Env,
	q board.AnswerRequest, credentialID string) (string, error) {
	start, err := board.DecodeTeamCreateBrowserStartPayload(q.Payload)
	if q.Action != board.ActionTeamCreate || err != nil || q.ActionID != start.ActionID {
		return "", errors.New("invalid browser team creation")
	}
	previewedAt, err := teamNewBrowserConfirmationTime(start, env.Now())
	if err != nil {
		return "", err
	}
	if result, done := ownerAnswerPreflight(store, env, q); done {
		return "", errors.New(result.Reason)
	}
	request, err := board.DecodeTeamCreatePayload(start.Request)
	if err != nil {
		return "", errors.New(teamNewBrowserChangedRefusal)
	}
	if err := board.ValidateBrowserTeamCreateRequest(request); err != nil {
		return "", err
	}
	state, err := store.ReadContext(ctx)
	if err != nil {
		return "", errors.New("the published board is unavailable")
	}
	preview, _, err := authority.buildPreview(ctx, store, env, state, request, start.ActionID, previewedAt)
	if err != nil {
		return "", errors.New(teamNewBrowserChangedRefusal)
	}
	if err := authority.verifyConfirmationDigest(start, request, preview.TrustToken); err != nil {
		return "", err
	}
	if !preview.PasskeyRequired {
		return "", errors.New("team creation does not require a passkey")
	}
	return board.TeamCreateSignoffDigest(credentialID, start.ActionID, start.ConfirmationDigest), nil
}
