//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// wakeOwnerMarkFile records the requests to the owner that the seat's tab was
// marked for. An id stays while the request is in the seat's mail of the last
// 14 days, so each request marks at most once.
const wakeOwnerMarkFile = ".wake-owner-marks.json"

type wakeOwnerMarkRecord struct {
	IDs []string `json:"ids,omitempty"`
}

// wakeOwnerMarks marks the seat's terminal tab once for each open request the
// seat asked the owner. seen holds the settled versions of the seat's mail
// folders from before the last good look: a look with no change reads
// nothing. marked is the record as this process knows it. Each kind of
// record error, and each skipped message file, is returned once per process.
// A read or mark error is returned once until the next good look.
type wakeOwnerMarks struct {
	seen         *[3]fsq.FileVersion
	marked       map[string]bool
	skipped      map[string]bool
	readFailed   bool
	scanFailed   bool
	emitFailed   bool
	recordFailed bool
}

// logOnce returns err and sets *failed, or returns nil when *failed is
// already set, so a fault that lasts gives one log line.
func logOnce(failed *bool, err error) error {
	if *failed {
		return nil
	}
	*failed = true
	return err
}

// wakeOwnerAsked reads the headers in me's own mailbox from the last 14 days.
// It returns the ids it read, the open requests that me asked the owner by the
// rule of amq owner list, and the files it skipped because they could not be
// read, as amq owner list skips them.
func wakeOwnerAsked(root, session, me string, now time.Time) (map[string]bool, []string, []thread.Skipped, error) {
	cutoff := now.Add(-thread.DefaultObligationMaxAge)
	var skipped []thread.Skipped
	scan, err := thread.CollectAll([]thread.ScanRoot{{Session: session, Root: root, Agents: []string{me}}}, cutoff, nil, func(path string, err error) error {
		skipped = append(skipped, thread.Skipped{Path: path, Error: err.Error()})
		return nil
	})
	if err != nil {
		return nil, nil, nil, err
	}
	held := make(map[string]bool, len(scan.Entries))
	for _, entry := range scan.Entries {
		held[entry.ID] = true
	}
	owner, _ := ownerask.Requests(scan.Entries, cutoff)
	var open []string
	for _, ob := range owner {
		if !ob.Closed && ob.Requester == (thread.Participant{Session: session, Handle: me}) {
			open = append(open, ob.Opener.ID)
		}
	}
	return held, open, skipped, nil
}

// look marks the tab, through the wake's attention output, for the open
// requests the seat asked the owner that are not in its record. The title is
// never cleared: the harness's next title write replaces it. The folder
// versions move forward only after a good read and mark, or when no request
// is new, so a read or mark error is tried again at the next tick.
func (m *wakeOwnerMarks) look(cfg *wakeConfig, agentDir *wakeAgentDir, now time.Time) (retErr error) {
	var versions [3]fsq.FileVersion
	stable := true
	for i, dir := range historyMessageDirs(cfg.root, cfg.me) {
		version, settled, err := fsq.StatVersion(dir, now)
		versions[i], stable = version, stable && settled && err == nil
	}
	if stable && m.seen != nil && *m.seen == versions {
		return nil
	}
	if m.marked == nil {
		marked, err := readWakeOwnerMarks(agentDir)
		if err != nil {
			// Nothing marks until the record is read, so no mark repeats.
			return logOnce(&m.readFailed, err)
		}
		m.marked = marked
	}
	// SHORTCUT: full 14-day header re-read per folder change; use
	// thread.CollectAllCached with an in-memory cache if a seat's 14-day mail
	// grows ~10x.
	held, open, skipped, err := wakeOwnerAsked(cfg.root, cfg.session, cfg.me, now)
	if err != nil {
		return logOnce(&m.scanFailed, err)
	}
	// The requests that were read still mark. A skipped file keeps the old
	// folder versions, so the next tick reads it again.
	stable = stable && len(skipped) == 0
	if m.skipped == nil {
		m.skipped = map[string]bool{}
	}
	var skipErr error
	for _, skip := range skipped {
		if !m.skipped[skip.Path] {
			m.skipped[skip.Path] = true
			skipErr = errors.Join(skipErr, fmt.Errorf("skip %s: %s", skip.Path, skip.Error))
		}
	}
	defer func() { retErr = errors.Join(skipErr, retErr) }()
	fresh := slices.DeleteFunc(open, func(id string) bool { return m.marked[id] })
	if len(fresh) > 0 {
		title, body := wakeHumanOwnerWaitNotice(cfg.humanAddress, len(fresh))
		if err := emitWakeAttention(cfg, wakePayload{text: title + ": " + body, provenance: wakePayloadSystemFixed, humanTitle: title, humanBody: body}); err != nil {
			return logOnce(&m.emitFailed, err)
		}
	}
	m.scanFailed, m.emitFailed = false, false
	if stable {
		m.seen = &versions
	}
	before := len(m.marked)
	// A file that could not be read is not gone, so only a clean look drops ids.
	if len(skipped) == 0 {
		maps.DeleteFunc(m.marked, func(id string, _ bool) bool { return !held[id] })
	}
	if len(fresh) == 0 && len(m.marked) == before {
		return nil
	}
	for _, id := range fresh {
		m.marked[id] = true
	}
	if err := writeWakeOwnerMarks(agentDir, m.marked); err != nil {
		// The ids stay marked in this process, so no second mark follows.
		return logOnce(&m.recordFailed, err)
	}
	return nil
}

// readWakeOwnerMarks reads the record through the retained seat folder.
func readWakeOwnerMarks(agentDir *wakeAgentDir) (map[string]bool, error) {
	var record wakeOwnerMarkRecord
	err := withWakeLifecycleGuardInDir(agentDir, wakeGuardWait, func(dirfd int) error {
		data, _, exists, err := readWakeRepairMetadataAt(dirfd, wakeOwnerMarkFile, "wake owner marks", filepath.Join(agentDir.path, wakeOwnerMarkFile), maxWakeMetadataFileBytes)
		if err != nil || !exists {
			return err
		}
		if err := json.Unmarshal(data, &record); err != nil {
			return fmt.Errorf("parse wake owner marks: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return coopIDSet(record.IDs), nil
}

// writeWakeOwnerMarks replaces the record through the retained seat folder.
func writeWakeOwnerMarks(agentDir *wakeAgentDir, marked map[string]bool) error {
	data, err := json.Marshal(wakeOwnerMarkRecord{IDs: slices.Sorted(maps.Keys(marked))})
	if err != nil {
		return err
	}
	return withWakeLifecycleGuardInDir(agentDir, wakeGuardWait, func(dirfd int) error {
		return installWakeMetadataAt(dirfd, agentDir, wakeOwnerMarkFile, "wake owner marks", append(data, '\n'), maxWakeMetadataFileBytes, false)
	})
}

// markOwnerWait runs at wake start and at each maintenance tick, after the
// doorbell work. An error is logged; it never stops the wake.
func (l *wakeLoop) markOwnerWait() {
	if err := l.ownerMarks.look(&l.cfg, l.ordinaryAgentDir, time.Now()); err != nil {
		_ = writeWakeDiagnostic(&l.cfg, "amq wake: owner tab mark: %v\n", err)
	}
}
