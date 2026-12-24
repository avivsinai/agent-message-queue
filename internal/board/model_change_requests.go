package board

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

const maxModelChangeRecords = 512

// readModelChanges reads only the board-owned action journal. Missing action
// state is not a failed send. Corrupt, excessive or unsafe model-request state
// is an error so the page cannot turn an unknown outcome into a fresh request.
// Other owner actions do not count against the model-request bound.
func (s Store) readModelChanges() (requests []CoderModelRequest, retErr error) {
	dir := filepath.Join(s.Dir, "owner-actions")
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []CoderModelRequest{}, nil
	}
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("owner model requests are unavailable")
	}
	handle, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := handle.Close(); err != nil && retErr == nil {
			requests, retErr = nil, errors.New("close owner model request journal")
		}
	}()
	requests = []CoderModelRequest{}
	for {
		entries, readErr := handle.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, readErr
		}
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || !validOwnerActionID(id) || entry.IsDir() {
				continue
			}
			record, found, err := s.readOwnerAction(id)
			if err != nil || !found {
				return nil, errors.New("owner model request is unreadable")
			}
			if record.ModelChange == nil {
				request, found, err := modelReplacementRequest(id, record)
				if err != nil {
					return nil, err
				}
				if found {
					if len(requests) >= maxModelChangeRecords {
						return nil, errors.New("too many owner model requests to inspect safely")
					}
					requests = append(requests, request)
				}
				continue
			}
			if len(requests) >= maxModelChangeRecords {
				return nil, errors.New("too many owner model requests to inspect safely")
			}
			if record.ActionID != id || record.Version != ownerSendRecordVersion || !validOwnerModelChange(*record.ModelChange) {
				return nil, errors.New("invalid owner model request")
			}
			created, ok := ownerActionTime(id)
			if !ok || record.State != OwnerActionPending && record.State != OwnerSendSent && record.State != OwnerActionRefused {
				return nil, errors.New("unknown owner model request state")
			}
			threadID := ownerRecipientThread(record.ModelChange.Lead)
			request := CoderModelRequest{ActionID: id, State: "unknown", Session: record.ModelChange.Session,
				Handle: record.ModelChange.Handle, Model: record.ModelChange.Model, Lead: record.ModelChange.Lead,
				Thread: threadID, RequestedAt: created, CheckThread: ownerThreadCheck(s.BaseRoot, record.ModelChange.Session, threadID)}
			if record.State == OwnerActionRefused {
				if !record.Terminal || record.Result.Reason == "" {
					return nil, errors.New("invalid owner model request refusal")
				}
				request.State, request.Reason = "refused", record.Result.Reason
			}
			if record.State == OwnerSendSent {
				if record.Result.ID == "" || record.Result.Recipient != record.ModelChange.Lead || record.Result.Thread != threadID || record.Result.ActionID != id {
					return nil, errors.New("inconsistent owner model request result")
				}
				request.State = "requested"
			}
			requests = append(requests, request)
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
	}
	sort.Slice(requests, func(i, j int) bool { return requests[i].ActionID > requests[j].ActionID })
	return requests, nil
}

func modelReplacementRequest(id string, record OwnerActionRecord) (CoderModelRequest, bool, error) {
	replacement, found := DecodeOwnerModelReplacement(record.Payload)
	if !found {
		return CoderModelRequest{}, false, nil
	}
	if record.ActionID != id || record.Version != ownerSendRecordVersion {
		return CoderModelRequest{}, true, errors.New("invalid model replacement record")
	}
	created, ok := ownerActionTime(id)
	if !ok {
		return CoderModelRequest{}, true, errors.New("invalid model replacement time")
	}
	request := CoderModelRequest{ActionID: id, State: "unknown", Session: replacement.Session,
		Handle: replacement.Handle, Model: replacement.Model, RequestedAt: created}
	switch record.State {
	case OwnerActionPending:
		if record.Terminal {
			return CoderModelRequest{}, true, errors.New("terminal pending model replacement")
		}
	case OwnerActionDone:
		if !record.Terminal || record.Result.ID == "" || record.Result.Recipient != replacement.Handle || record.Result.ActionID != id {
			return CoderModelRequest{}, true, errors.New("inconsistent model replacement result")
		}
		request.State = "replaced"
	case OwnerActionRefused:
		if !record.Terminal || record.Result.Reason == "" {
			return CoderModelRequest{}, true, errors.New("invalid model replacement refusal")
		}
		request.State, request.Reason, request.askedTrustDigest = "refused", record.Result.Reason, replacement.AskedTrustDigest
	default:
		return CoderModelRequest{}, true, errors.New("unknown model replacement state")
	}
	return request, true, nil
}

// AskedModelTrust reports whether a refused replacement of the same seat and
// model asked the owner to confirm this digest. A confirmation of another seat,
// session, model or digest never reaches the launch command.
func (s Store) AskedModelTrust(q AnswerRequest) (bool, error) {
	digest := ConfirmedModelTrustDigest(q)
	requests, err := s.readModelChanges()
	if err != nil || digest == "" {
		return false, err
	}
	return slices.ContainsFunc(requests, func(request CoderModelRequest) bool {
		return request.Session == q.Session && request.Handle == q.Handle && request.Model == q.Model && request.askedTrustDigest == digest
	}), nil
}

func ownerThreadCheck(base, session, threadID string) string {
	action, _ := ShowThread(filepath.Join(base, session), session, threadID)
	return action.Command
}

// attachModelRequests keeps only exact session and coder matches. The record
// does not itself create a coder. A saved request is past-tense send evidence,
// not proof that a declared alias or harness-reported model changed.
func attachModelRequests(rows []CoderRow, requests []CoderModelRequest) {
	for i := range rows {
		for j := range requests {
			if requests[j].Session != rows[i].Session || requests[j].Handle != rows[i].Handle {
				continue
			}
			request := requests[j]
			rows[i].ModelRequest = &request
			break
		}
	}
}
