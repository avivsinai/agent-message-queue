package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapslot"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
)

type seatWorktreePreview struct {
	Key  string `json:"key"`
	Path string `json:"path"`
	Base string `json:"base"`
	Head string `json:"head"`
}

type seatPreviewReport struct {
	Schema           string              `json:"schema"`
	Seat             string              `json:"seat"`
	Session          string              `json:"session"`
	Repository       string              `json:"repository"`
	Worktree         seatWorktreePreview `json:"worktree"`
	DestinationAlias string              `json:"destination_alias"`
	PeerPinned       bool                `json:"peer_pinned"`
	LocalOnly        bool                `json:"local_only"`
	QueueOpen        bool                `json:"queue_open"`
	Reserved         bool                `json:"reserved"`
	Exported         bool                `json:"exported"`
}

// seatPreview inspects one explicit tree. It does not use export's empty
// selection, ask a peer about its state, or create transfer evidence.
func seatPreview(ctx context.Context, env, seat, alias, repoID, worktreeKey string) (seatPreviewReport, error) {
	report := seatPreviewReport{Schema: "amq/zap-seat-preview/v1", DestinationAlias: alias, LocalOnly: true, Reserved: false, Exported: false}
	dest, err := xferv3.ParseDest(alias)
	if err != nil {
		return report, err
	}
	if worktreeKey == "" {
		return report, fmt.Errorf("expected seat preview ENV --seat [SESSION/]HANDLE --to HOST/AGENT --worktree REL [--repo ID]")
	}
	localSeat, requestedSession, err := parseSeatPreviewSeat(seat)
	if err != nil {
		return report, err
	}
	report.Seat = localSeat
	slot, err := zapslot.Load(env)
	if err != nil {
		return report, err
	}
	source := planReport{Peer: dest.Host().String()}
	marker, err := source.inspectSource(ctx, slot)
	if err != nil {
		return report, err
	}
	if _, err := zaptx.Observe(marker, source.Source); err != nil {
		return report, err
	}
	scope := source.Scope
	if !slices.Contains(scope.Seats, localSeat) {
		return report, fmt.Errorf("MEMBERSHIP: local seat %q is not declared in the committed scope", localSeat)
	}
	matches := make([]string, 0, 1)
	for _, session := range append([]string{""}, scope.Sessions...) {
		if requestedSession != "" && requestedSession != session {
			continue
		}
		root, err := openSeatPreviewRoot(slot.Root, session)
		if err != nil {
			return report, err
		}
		found, err := seatPreviewMailbox(root, localSeat)
		closeErr := root.Close()
		if err != nil {
			return report, err
		}
		if closeErr != nil {
			return report, closeErr
		}
		if found {
			matches = append(matches, session)
		}
	}
	if len(matches) != 1 {
		return report, fmt.Errorf("MEMBERSHIP: seat %q has %d matching local mailbox roots; expected exactly one", localSeat, len(matches))
	}
	report.Session = matches[0]
	if report.Session != "" {
		report.Session = "session/" + report.Session
	} else {
		report.Session = "base"
	}
	root, err := openSeatPreviewRoot(slot.Root, matches[0])
	if err != nil {
		return report, err
	}
	report.PeerPinned, err = seatPreviewPeer(root, dest)
	closeErr := root.Close()
	if err != nil {
		return report, err
	}
	if closeErr != nil {
		return report, closeErr
	}
	if repoID == "" && len(scope.Repositories) > 1 {
		return report, fmt.Errorf("INVALID_SCOPE: use --repo REPO_ID with multiple repositories")
	}
	selected := -1
	for i := range scope.Repositories {
		repo := &scope.Repositories[i]
		if repoID != "" && repo.ID != repoID {
			continue
		}
		for _, key := range repo.Worktrees {
			if key != worktreeKey {
				continue
			}
			if selected >= 0 {
				return report, fmt.Errorf("INVALID_SCOPE: worktree %q is ambiguous; use --repo REPO_ID", worktreeKey)
			}
			selected = i
		}
	}
	if selected < 0 {
		return report, fmt.Errorf("NO_WORKTREES: worktree %q is not declared in the selected repository", worktreeKey)
	}
	report.Repository = scope.Repositories[selected].ID
	repo := planRepository{ID: report.Repository, Worktrees: []string{worktreeKey}}
	paths, err := repo.paths(ctx, slot.Workspace, slot.Control)
	if err != nil {
		return report, err
	}
	plans, err := workspace.ZapPlanWorktrees(ctx, paths[0], paths)
	if err != nil {
		return report, err
	}
	if len(plans) != 1 {
		return report, fmt.Errorf("NOT_A_WORKTREE: selection no longer matches one registered worktree")
	}
	rel, err := filepath.Rel(slot.Workspace, plans[0].Path)
	if err != nil || !filepath.IsLocal(rel) || filepath.ToSlash(rel) != worktreeKey {
		return report, fmt.Errorf("UNSAFE_PATH: worktree differs from the explicit workspace selection")
	}
	report.Worktree = seatWorktreePreview{Key: worktreeKey, Path: filepath.ToSlash(rel), Base: plans[0].Head, Head: plans[0].Head}
	fresh, err := zapslot.Load(env)
	if err != nil || fresh != slot {
		return report, zapslot.ErrMoved
	}
	gate, current, err := zapgate.Status(slot.Root)
	if err != nil || current != marker || gate != source.Source || gate.State != zapgate.StateOpen {
		return report, fmt.Errorf("UNSETTLED_STATE: source changed during preview")
	}
	report.QueueOpen = true
	return report, nil
}

func parseSeatPreviewSeat(value string) (seat, session string, err error) {
	parts := strings.Split(value, "/")
	if len(parts) > 2 || (len(parts) == 2 && parts[0] == "") {
		return "", "", fmt.Errorf("MEMBERSHIP: use --seat HANDLE or SESSION/HANDLE")
	}
	seat = parts[len(parts)-1]
	if len(parts) == 2 {
		session = parts[0]
	}
	if err := fsq.ValidateHandle(seat); err != nil {
		return "", "", fmt.Errorf("MEMBERSHIP: invalid local seat: %w", err)
	}
	if session != "" && !zapstate.Session(session) {
		return "", "", fmt.Errorf("MEMBERSHIP: invalid local session %q", session)
	}
	return seat, session, nil
}

func openSeatPreviewRoot(base, session string) (*fsq.DeliveryRoot, error) {
	path := base
	if session != "" {
		path = filepath.Join(base, session)
	}
	id, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, id)
}

func seatPreviewMailbox(root *fsq.DeliveryRoot, seat string) (bool, error) {
	inventory, err := fsq.InspectMailboxLayoutForHandles(root, seat)
	if err != nil {
		return false, err
	}
	if len(inventory.Mailboxes) != 1 {
		return false, fmt.Errorf("MEMBERSHIP: no mailbox inventory for local seat %q", seat)
	}
	mailbox := inventory.Mailboxes[0]
	absent := false
	for _, path := range mailbox.Paths {
		if path.Path == "." {
			absent = path.State == fsq.MailboxPathMissing
		}
	}
	if absent {
		return false, nil
	}
	if mailbox.Status != "ok" || mailbox.Handle != seat {
		return false, fmt.Errorf("MEMBERSHIP: local seat %q has an invalid mailbox layout: %s", seat, strings.Join(mailbox.Issues, ","))
	}
	return true, nil
}

func seatPreviewPeer(root *fsq.DeliveryRoot, dest xferv3.Dest) (bool, error) {
	if _, err := xferv3.LoadPeerFromDeliveryRoot(root, dest.Host()); err != nil {
		return false, seatPreviewMissingPin(err)
	}
	if _, _, err := bridge.LoadTrustedFromDeliveryRoot(root, dest.Host().String()); err != nil {
		return false, seatPreviewMissingPin(err)
	}
	local, err := bridge.LoadHostIDFromDeliveryRoot(root)
	if err != nil {
		return false, seatPreviewMissingPin(err)
	}
	if local == dest.Host().String() {
		return false, fmt.Errorf("NOT_AUTHORIZED: destination host is local")
	}
	if err := bridge.CheckIdentity(root); err != nil {
		return false, err
	}
	return true, nil
}

func seatPreviewMissingPin(err error) error {
	if os.IsNotExist(err) || errors.Is(err, xferv3.ErrNoPeer) {
		return fmt.Errorf("PEER_NOT_PINNED: pin the destination host in the selected seat's local root with amq-bridge peer add")
	}
	return err
}

func zapRunSeatPreview(args []string, stdout io.Writer, jsonOut bool) int {
	if len(args) == 0 {
		return zapSeatPreviewUsage()
	}
	fs := flag.NewFlagSet("seat preview", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	seat := fs.String("seat", "", "local seat, optionally session-qualified (required)")
	alias := fs.String("to", "", "pinned destination host/agent (required)")
	worktree := fs.String("worktree", "", "declared worktree key (required)")
	repo := fs.String("repo", "", "repository id (required with multiple repositories)")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return zapSeatPreviewUsage()
	}
	if fs.NArg() != 0 || *seat == "" || *alias == "" || *worktree == "" {
		return zapSeatPreviewUsage()
	}
	report, err := seatPreview(zapCommandContext(), args[0], *seat, *alias, *repo, *worktree)
	if err != nil {
		return rootError(err, jsonOut)
	}
	if jsonOut {
		return zapPrintJSON(report)
	}
	fmt.Fprintf(stdout, "seat %s session %s repository %s\n", report.Seat, report.Session, report.Repository)
	fmt.Fprintf(stdout, "worktree %s base %s\n", report.Worktree.Key, report.Worktree.Base)
	fmt.Fprintf(stdout, "destination %s pinned %t local root\n", report.DestinationAlias, report.PeerPinned)
	fmt.Fprintln(stdout, "local preview only; queue open; no export or reservation; pin proves the host only; remote workspace and mailbox not checked")
	return 0
}

func zapSeatPreviewUsage() int {
	fmt.Fprintln(os.Stderr, "usage: amq-zap seat preview ENV --seat [SESSION/]HANDLE --to HOST/AGENT --worktree REL [--repo ID] [--json]")
	return exitcode.ExitUsage
}
