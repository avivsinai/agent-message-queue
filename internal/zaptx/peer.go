// Package zaptx records one slot's side of a transfer. A journal is evidence,
// never permission to enable writes or to trust a remote host.
package zaptx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

// Peer exchanges a single transaction over an authenticated connection.
// Offer streams the artifacts in descriptor order.
type Peer interface {
	Probe(context.Context, Probe) (ProbeOK, error)
	Hello(context.Context, Hello) (HelloOK, error)
	Offer(context.Context, Offer, io.Reader) error
	Prepared(context.Context) (Prepared, error)
	Grant(context.Context, Grant) error
	Activated(context.Context) (Activated, error)
	Ack(ctx context.Context, tx string) error
	Abort(ctx context.Context, tx string) error
}

// Probe checks a pinned destination without starting a transaction.
type Probe struct {
	Proto         int    `json:"proto"`
	Env           string `json:"env"`
	SrcSlot       string `json:"src_slot"`
	TrackerRemote string `json:"tracker_remote,omitempty"`
}

type ProbeGate struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

type ProbeTransfer struct {
	ID  string        `json:"id"`
	Age time.Duration `json:"age"`
}

type ProbeTransferPage struct {
	After string `json:"after,omitempty"`
}

type ProbeTransfers struct {
	Count     int             `json:"count"`
	Transfers []ProbeTransfer `json:"transfers"`
	More      bool            `json:"more,omitempty"`
}

type ProbeOK struct {
	Versions           map[string]string `json:"versions"`
	DstSlotReserved    bool              `json:"dst_slot_reserved"`
	DstSlotIncarnation string            `json:"dst_slot_incarnation"`
	Gate               ProbeGate         `json:"gate"`
	Epoch              uint64            `json:"epoch"`
	Activated          bool              `json:"activated"`
	Surrendered        bool              `json:"surrendered"`
	TrackerRemote      string            `json:"tracker_remote,omitempty"`
}

// Pull asks the authenticated peer to become the source of a return
// transfer. DstSlot is the dialing (destination) side's local incarnation
// and Epoch is the destination's own reserved epoch from its local evidence;
// the source never synthesizes the peer epoch from its own history. The
// destination revalidates gate, epoch, tracker and bindings before HelloOK.
// No path, waiver or grant is delegated to the frame.
type Pull struct {
	ResumeTx  string            `json:"resume_tx,omitempty"`
	AbortOnly bool              `json:"abort_only,omitempty"`
	Proto     int               `json:"proto"`
	Env       string            `json:"env"`
	DstSlot   string            `json:"dst_slot"`
	Epoch     uint64            `json:"epoch"`
	Versions  map[string]string `json:"versions"`
}

type Hello struct {
	TrackerRemote string            `json:"tracker_remote,omitempty"`
	Proto         int               `json:"proto"`
	Tx            string            `json:"tx"`
	Env           string            `json:"env"`
	SrcSlot       string            `json:"src_slot"`
	DstSlot       string            `json:"dst_slot"`
	Role          string            `json:"role"`
	Epoch         uint64            `json:"epoch"`
	Predecessor   string            `json:"predecessor_grant"`
	Nonce         string            `json:"nonce"`
	Versions      map[string]string `json:"versions"`
}

type HelloOK struct {
	Versions map[string]string `json:"versions"`
}

// WorktreeBinding connects an export entry to its portable scope path.
// The receiver resolves that path against its own committed scope.
type WorktreeBinding struct {
	EntryID string `json:"entry_id"`
	Path    string `json:"path"`
}

type Artifact struct {
	Name      string            `json:"name"`
	Size      int64             `json:"size"`
	SHA256    string            `json:"sha256"`
	RepoID    string            `json:"repo_id,omitempty"`
	Worktrees []WorktreeBinding `json:"worktrees,omitempty"`
}

// ValidateArtifacts checks the same portable descriptor contract on the
// wire and on return. A destination must also match its committed scope.
func ValidateArtifacts(artifacts []Artifact) error {
	if len(artifacts) == 0 {
		return errors.New("PROTO_MISMATCH: offer carries no artifacts")
	}
	repos := make(map[string]bool)
	for i, a := range artifacts {
		if a.Size < 0 || !hexID(a.SHA256, 64) {
			return errors.New("PROTO_MISMATCH: invalid artifact size or digest")
		}
		if i == 0 {
			if a.Name != "root" || a.RepoID != "" || a.Worktrees != nil {
				return errors.New("PROTO_MISMATCH: invalid root descriptor")
			}
			continue
		}
		if a.Name != fmt.Sprintf("repo-%d", i-1) || !zapstate.Safe(a.RepoID) || strings.Contains(a.RepoID, "/") || repos[a.RepoID] || len(a.Worktrees) == 0 {
			return fmt.Errorf("PROTO_MISMATCH: invalid repository descriptor at %d", i)
		}
		repos[a.RepoID] = true
		ids := make(map[string]bool, len(a.Worktrees))
		prev := ""
		for _, w := range a.Worktrees {
			if !hexID(w.EntryID, 12) || ids[w.EntryID] || !zapstate.Safe(w.Path) || w.Path <= prev {
				return fmt.Errorf("PROTO_MISMATCH: invalid or unordered worktree binding in %s", a.Name)
			}
			ids[w.EntryID] = true
			prev = w.Path
		}
	}
	return nil
}

type Offer struct {
	Tx             string     `json:"tx"`
	ManifestDigest string     `json:"manifest_digest"`
	Artifacts      []Artifact `json:"artifacts"`
}
type Prepared struct {
	Tx     string `json:"tx"`
	Digest string `json:"digest"`
	Nonce  string `json:"nonce"`
}
type Grant struct {
	Tx        string `json:"tx"`
	GrantHash string `json:"grant_hash"`
	Epoch     uint64 `json:"epoch"`
}
type Activated struct {
	Tx    string `json:"tx"`
	Epoch uint64 `json:"epoch"`
}

// Slot is an operator binding or reservation read locally, never from a frame.
// Role is this host's role. History describes the last consumed grant and
// any outstanding attempt, under the same slot lock.
type Slot struct{ Env, Local, Remote, Peer, Role string }
type History struct {
	Reclaimed bool
	Fenced    bool
	Epoch     uint64
	GrantHash string
	PendingTx string
	Pending   *Begin
}

var ErrUnauthorized = errors.New("NOT_AUTHORIZED: peer or transaction does not match the local slot")

// Authorize checks the authenticated host and remote role before reading
// artifacts. A reconnect must identify the same attempt as the journal.
func Authorize(peerHostID string, h Hello, slot Slot, history History) error {
	if h.Proto != 1 {
		return errors.New("PROTO_MISMATCH: expected zap protocol 1")
	}
	b := Begin{Env: h.Env, SrcSlot: h.SrcSlot, DstSlot: h.DstSlot, Role: slot.Role, Peer: peerHostID, Epoch: h.Epoch, Predecessor: h.Predecessor, Nonce: h.Nonce}
	if !ValidTx(h.Tx) || !b.valid() || slot.Peer != peerHostID || slot.Env != h.Env ||
		slot.Local != b.local() || slot.Remote != b.remote() || h.Role != opposite(slot.Role) ||
		history.GrantHash != h.Predecessor || history.Epoch+1 != h.Epoch {
		return ErrUnauthorized
	}
	if history.Pending != nil || history.PendingTx != "" {
		if history.Pending == nil || history.PendingTx != h.Tx || *history.Pending != b {
			return ErrUnauthorized
		}
	}
	return nil
}
