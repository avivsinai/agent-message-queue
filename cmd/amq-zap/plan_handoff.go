package main

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

// handoffCandidate is the immutable message metadata used by the shared
// selection rule. Push gathers the same fields after fencing the queue.
type handoffCandidate struct {
	Root, Seat, ID string
	Created        time.Time
}

// selectHandoffs chooses the newest current-tenure self-sent status note
// labelled zap-handoff for every incoming mailbox. Waivers are explicit.
func selectHandoffs(candidates []handoffCandidate, mailboxes []zapstate.Handoff, tenure time.Time, hasTenure bool, waived map[zapstate.Handoff]bool, baseRoot string) ([]zapstate.Handoff, error) {
	selected := make(map[zapstate.Handoff]handoffCandidate)
	for _, candidate := range candidates {
		key := zapstate.Handoff{Root: candidate.Root, Seat: candidate.Seat}
		if candidate.ID == "" || hasTenure && !candidate.Created.After(tenure) {
			continue
		}
		if current, ok := selected[key]; !ok || candidate.Created.After(current.Created) || candidate.Created.Equal(current.Created) && candidate.ID > current.ID {
			selected[key] = candidate
		}
	}
	result := make([]zapstate.Handoff, 0, len(mailboxes))
	for _, mailbox := range mailboxes {
		key := zapstate.Handoff{Root: mailbox.Root, Seat: mailbox.Seat}
		if waived[key] {
			result = append(result, zapstate.Handoff{Root: mailbox.Root, Seat: mailbox.Seat, Waived: true})
			continue
		}
		candidate, ok := selected[key]
		if !ok {
			commandRoot := baseRoot
			if mailbox.Root != "base" {
				commandRoot = filepath.Join(baseRoot, "sessions", strings.TrimPrefix(mailbox.Root, "session/"))
			}
			return nil, fmt.Errorf("HANDOFF_MISSING: %s:%s: send a handoff with amq send --root %s --me %s --to %s --allow-self --kind status --notify passive --labels zap-handoff --body 'Continue the saved work of this seat after the transfer.'", mailbox.Root, mailbox.Seat, hookfile.ShellQuote(commandRoot), mailbox.Seat, mailbox.Seat)
		}
		result = append(result, zapstate.Handoff{Root: mailbox.Root, Seat: mailbox.Seat, ID: candidate.ID})
	}
	slices.SortFunc(result, func(a, b zapstate.Handoff) int {
		if n := strings.Compare(a.Root, b.Root); n != 0 {
			return n
		}
		return strings.Compare(a.Seat, b.Seat)
	})
	return result, nil
}

// planHandoffs reads handoff metadata without claiming messages or changing
// receipts. It is also suitable for push after the source fence is closed.
func planHandoffs(root, workspace string, roots []zapstate.Root, waived map[zapstate.Handoff]bool) ([]zapstate.Handoff, error) {
	tenure, hasTenure, err := zaptx.TenureStart(root)
	if err != nil {
		return nil, err
	}
	id, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		return nil, err
	}
	base, err := fsq.OpenDeliveryRoot(root, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = base.Close() }()
	remaining := maps.Clone(waived)
	var mailboxes []zapstate.Handoff
	var candidates []handoffCandidate
	for _, family := range roots {
		dir := base
		if family.Key != "base" {
			dir, err = base.OpenDirectChild(strings.TrimPrefix(family.Key, "session/"))
			if err != nil {
				return nil, err
			}
		}
		for _, seat := range family.Mailboxes {
			mailbox := zapstate.Handoff{Root: family.Key, Seat: seat}
			mailboxes = append(mailboxes, mailbox)
			delete(remaining, mailbox)
			found, readErr := readHandoffCandidates(dir, family.Key, seat)
			if readErr != nil {
				if family.Key != "base" {
					_ = dir.Close()
				}
				return nil, readErr
			}
			candidates = append(candidates, found...)
		}
		if family.Key != "base" {
			if err := dir.Close(); err != nil {
				return nil, err
			}
		}
	}
	if len(remaining) != 0 {
		return nil, fmt.Errorf("HANDOFF_WAIVER_UNKNOWN: waiver names a mailbox outside the declared scope")
	}
	commandRoot, err := filepath.Rel(workspace, root)
	if err != nil || commandRoot == ".." || strings.HasPrefix(commandRoot, ".."+string(filepath.Separator)) {
		return nil, fmt.Errorf("INVALID_SCOPE: handoff root is outside the registered workspace")
	}
	// A workspace-relative root survives peer path redaction, so the same
	// remedy can be pasted in the project folder on either computer.
	return selectHandoffs(candidates, mailboxes, tenure, hasTenure, waived, commandRoot)
}

func readHandoffCandidates(root *fsq.DeliveryRoot, familyRoot, seat string) ([]handoffCandidate, error) {
	var result []handoffCandidate
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur} {
		dir := fsq.MailboxRootRelativePath(seat, leaf)
		entries, err := root.ReadDir(dir)
		if err != nil {
			if isNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("HANDOFF_UNREADABLE: %s:%s: %w", familyRoot, seat, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
				continue
			}
			header, err := format.ReadHeaderFileRoot(root, dir+"/"+entry.Name())
			if err != nil {
				return nil, fmt.Errorf("HANDOFF_UNREADABLE: %s:%s: %w", familyRoot, seat, err)
			}
			if header.From != seat || header.Kind != format.KindStatus || len(header.To) != 1 || header.To[0] != seat || !slices.Contains(header.Labels, "zap-handoff") {
				continue
			}
			created, err := time.Parse(time.RFC3339Nano, header.Created)
			if err != nil {
				return nil, fmt.Errorf("HANDOFF_UNREADABLE: %s:%s: invalid handoff time", familyRoot, seat)
			}
			result = append(result, handoffCandidate{Root: familyRoot, Seat: seat, ID: header.ID, Created: created})
		}
	}
	return result, nil
}

func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist)
}
