package team

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/launchapi"
)

// AddCoder appends one positional coder to an expected launched record.
func AddCoder(rootPath string, expected Record, coder Seat, subjectDigest string, now time.Time) (Record, error) {
	if now.IsZero() {
		return Record{}, errors.New("coder add time is required")
	}
	now = now.UTC().Round(0)
	if err := launchapi.ValidateDigest(subjectDigest); err != nil {
		return Record{}, fmt.Errorf("invalid launch subject: %w", err)
	}
	if expected.State != "open" || expected.origin() != OriginLaunched {
		return Record{}, errors.New("only an open launched team can add a coder")
	}
	if len(coder.Models) != 0 {
		return Record{}, errors.New("new coder model history is owned by internal/team")
	}
	coder.Models = []SeatModel{{Model: coder.Model, Since: now.Format(time.RFC3339)}}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = root.Close() }()
	layer, teams, err := openTeamDirs(root, false)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = layer.Close() }()
	defer func() { _ = teams.Close() }()
	var updated Record
	err = withRecordsLock(teams, func() error {
		current, raw, err := readRecordRaw(teams, expected.Name+".json")
		if err != nil {
			return err
		}
		if !recordsEqual(current, expected) {
			return fmt.Errorf("%w: team changed before coder add", ErrRecordExists)
		}
		for _, existing := range current.Coders {
			if existing.Handle != coder.Handle {
				continue
			}
			last := current.Coders[len(current.Coders)-1]
			if current.SubjectDigest == subjectDigest && last.Handle == coder.Handle && last.Program == coder.Program &&
				last.Model == coder.Model && last.Worktree == coder.Worktree && len(last.Models) != 0 {
				updated = current
				return nil
			}
			return fmt.Errorf("%w: coder %s is already recorded with different launch state", ErrRecordExists, coder.Handle)
		}
		var document map[string]json.RawMessage
		if err := json.Unmarshal(raw, &document); err != nil {
			return err
		}
		var coders []json.RawMessage
		if rawCoders, ok := document["coders"]; ok {
			if err := json.Unmarshal(rawCoders, &coders); err != nil {
				return err
			}
		}
		coderData, err := json.Marshal(coder)
		if err != nil {
			return err
		}
		coders = append(coders, coderData)
		document["coders"], err = json.Marshal(coders)
		if err != nil {
			return err
		}
		document["subject_digest"], err = json.Marshal(subjectDigest)
		if err != nil {
			return err
		}
		data, err := json.MarshalIndent(document, "", "  ")
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if len(data) > maxRecordBytes {
			return errors.New("team record exceeds 256 KiB")
		}
		updated, err = decodeRecord(data)
		if err != nil {
			return err
		}
		wanted := current
		wanted.SubjectDigest = subjectDigest
		wanted.Coders = append(slices.Clone(wanted.Coders), coder)
		if !recordsEqual(updated, wanted) {
			return errors.New("coder add changed fields outside the new coder and launch subject")
		}
		_, err = teams.WriteFileAtomic(".", expected.Name+".json", data, 0o600)
		return err
	})
	return updated, err
}
