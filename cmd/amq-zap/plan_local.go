package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
	"github.com/avivsinai/agent-message-queue/internal/zapworktree"
)

type planDestination struct {
	zaptx.ProbeOK
	PendingTransfers *zaptx.ProbeTransfers `json:"pending_transfers,omitempty"`
}

type planReport struct {
	Scope        planScope                                `json:"scope"`
	Source       zapgate.Gate                             `json:"source"`
	Peer         string                                   `json:"peer"`
	Version      string                                   `json:"version"`
	Classes      map[string]int                           `json:"classes"`
	Repositories map[string][]zapworktree.ZapWorktreePlan `json:"repositories"`
	Destination  planDestination                          `json:"destination"`
	Handoffs     []zapstate.Handoff                       `json:"handoffs"`
	RemoteStays  bool                                     `json:"remote_stays,omitempty"`
	roots        []zapstate.Root
}

// Inspect the pinned base without admission or a lock. A successful plan is
// advisory only. The transfer must recheck settlement after fencing.
func (p *planReport) inspectQueue(m zapgate.Marker) error {
	id, err := fsq.SnapshotDeliveryRoot(m.RootPath)
	if err != nil {
		return err
	}
	token, err := fsq.StableTreeIdentityInfo(id.FileInfo())
	if err != nil || !fsq.SamePersistedTreeIdentity(m.RootToken, token) {
		return fmt.Errorf("SLOT_MOVED: source directory changed")
	}
	base, err := fsq.OpenDeliveryRoot(m.RootPath, id)
	if err != nil {
		return err
	}
	defer func() { _ = base.Close() }()
	host, err := xferv3.ParseHost(p.Peer)
	if err != nil {
		return err
	}
	_, pinErr := xferv3.LoadPeerFromDeliveryRoot(base, host)
	_, _, trustErr := bridge.LoadTrustedFromDeliveryRoot(base, p.Peer)
	if pinErr != nil || trustErr != nil {
		return fmt.Errorf("PEER_NOT_PINNED: check the peer key and run amq-bridge peer add --root ROOT --from-line LINE --confirm-fingerprint FINGERPRINT")
	}
	local, err := bridge.LoadHostIDFromDeliveryRoot(base)
	if err != nil || local == p.Peer || bridge.CheckIdentity(base) != nil {
		return fmt.Errorf("NOT_AUTHORIZED: check local bridge identity and destination host")
	}
	manifest, err := familyManifest(base, m, false)
	if err != nil {
		return err
	}
	if p.RemoteStays, err = inspectRemoteState(base, manifest.Roots); err != nil {
		return err
	}
	present := make(map[string]bool)
	for _, r := range manifest.Roots {
		session, child := strings.CutPrefix(r.Key, "session/")
		present[session] = child
		if child && !slices.Contains(p.Scope.Sessions, session) {
			return &membershipError{kind: "session", name: session}
		}
	}
	for _, session := range p.Scope.Sessions {
		if !present[session] {
			return &membershipError{kind: "session", name: session, gone: true}
		}
	}
	seen := make(map[string]bool)
	for _, r := range manifest.Roots {
		for _, handle := range r.Mailboxes {
			seen[handle] = true
			if !slices.Contains(p.Scope.Seats, handle) {
				return &membershipError{kind: "mailbox", name: handle, root: r.Key}
			}
		}
	}
	p.roots = manifest.Roots
	p.Classes = make(map[string]int)
	for _, e := range manifest.Entries {
		p.Classes[e.Class]++
		if e.Class != "roster" {
			continue
		}
		name := e.Path
		if e.Root != "base" {
			name = filepath.Join(strings.TrimPrefix(e.Root, "session/"), name)
		}
		raw, err := readRecord(base, name)
		if err != nil {
			return err
		}
		cfg, err := zapstate.Roster(raw)
		if err != nil {
			return err
		}
		for _, handle := range cfg.Agents {
			seen[handle] = true
			if !slices.Contains(p.Scope.Seats, handle) {
				return &membershipError{kind: "roster seat", name: handle}
			}
		}
	}
	for _, handle := range p.Scope.Seats {
		if !seen[handle] {
			return &membershipError{kind: "seat", name: handle, gone: true}
		}
	}
	return nil
}

// membershipError is one difference between the queue and the committed scope.
// Its text names only the entry to change, which is the same for each command.
// The command that ran adds what it does with a mailbox that no agent uses.
type membershipError struct {
	kind, name string // A mailbox, a roster seat, a declared seat or a session.
	root       string // The queue of a mailbox: base or session/NAME.
	gone       bool   // Declared, but not in the queue.
}

func (e *membershipError) Error() string {
	list, unit := "seats", "seat"
	if e.kind == "session" {
		list, unit = "sessions", "session"
	}
	if e.gone {
		return fmt.Sprintf("MEMBERSHIP: declared %s %q is not in the queue: remove %q from %q in .amq/zap.json and commit the file", unit, e.name, e.name, list)
	}
	// An unused seat too: amq cleanup removes a mailbox and leaves its handle in
	// the roster.
	return fmt.Sprintf("MEMBERSHIP: undeclared %s %q: add %q to %q in .amq/zap.json and commit the file, also when the %s is not used", e.kind, e.name, e.name, list, unit)
}

// nameWaiver adds the option of plan and push for a mailbox that no agent uses.
func nameWaiver(err error) error {
	var member *membershipError
	if !errors.As(err, &member) || member.kind != "mailbox" {
		return err
	}
	mailbox := member.name
	if member.root != "base" {
		mailbox = member.root + ":" + mailbox
	}
	return fmt.Errorf("%w; if no agent uses this mailbox, also give plan and push --no-handoff %s", err, mailbox)
}

func (repo planRepository) paths(ctx context.Context, dir, control string) ([]string, error) {
	paths := make([]string, len(repo.Worktrees))
	for i, path := range repo.Worktrees {
		paths[i] = filepath.Join(dir, filepath.FromSlash(path))
		info, err := os.Lstat(paths[i])
		if err != nil {
			return nil, err
		}
		if err := zapworktree.ZapCheckTransferSource(ctx, paths[i], path, repo.ID); err != nil {
			return nil, err
		}
		if !info.IsDir() || zapgate.CheckOutside(control, info) != nil {
			return nil, fmt.Errorf("UNSAFE_PATH: keep slot control data outside selected worktrees")
		}
	}
	return paths, nil
}

func (p *planReport) inspectGit(ctx context.Context, dir, control string) error {
	p.Repositories = make(map[string][]zapworktree.ZapWorktreePlan)
	for _, repo := range p.Scope.Repositories {
		paths, err := repo.paths(ctx, dir, control)
		if err != nil {
			return err
		}
		trees, err := zapworktree.ZapPlanWorktrees(ctx, paths[0], paths)
		if err != nil {
			return err
		}
		for i := range trees {
			rel, err := filepath.Rel(dir, trees[i].Path)
			if err != nil || !filepath.IsLocal(rel) {
				return fmt.Errorf("UNSAFE_PATH: worktree outside the registered workspace")
			}
			trees[i].Path = filepath.ToSlash(rel)
		}
		p.Repositories[repo.ID] = trees
	}
	return nil
}

// Recheck the source after the network round trip so a concurrent pause
// or slot replacement invalidates the report.
func (p *planReport) checkDestination(m zapgate.Marker, dst zaptx.ProbeOK) error {
	if !dst.DstSlotReserved || dst.DstSlotIncarnation == "" || dst.DstSlotIncarnation == m.Incarnation {
		return fmt.Errorf("NOT_AUTHORIZED: check the destination slot reservation")
	}
	fresh := !dst.Activated && dst.Epoch == 0 && dst.Gate.State == zapgate.StateOpen && dst.Gate.Reason == ""
	returning := dst.Surrendered && dst.Epoch > 0 && dst.Gate.State == zapgate.StateClosed && dst.Gate.Reason == zapgate.ReasonSurrendered
	if !fresh && !returning {
		return fmt.Errorf("UNSETTLED_STATE: destination is neither a fresh reservation nor a surrendered slot")
	}
	if dst.Versions["amq"] != p.Version || dst.Versions["zap_proto"] != "1" || dst.Versions["root_schema"] != zapstate.Schema {
		return fmt.Errorf("VERSION_MISMATCH: align AMQ versions on both hosts")
	}
	if dst.TrackerRemote != p.Scope.Tracker.Remote {
		return fmt.Errorf("TRACKER_UNAVAILABLE: destination cannot reach the declared tracker remote")
	}
	g, current, err := zapgate.Status(m.RootPath)
	if err != nil || current != m || g != p.Source {
		return fmt.Errorf("SLOT_MOVED: source changed during plan")
	}
	p.Destination.ProbeOK = dst
	return nil
}
