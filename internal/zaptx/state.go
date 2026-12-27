package zaptx

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/zapgate"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

const (
	Source      = "source"
	Destination = "destination"
)

var (
	ErrConflict   = errors.New("TX_CONFLICT: transaction evidence does not match")
	ErrBusy       = errors.New("TX_IN_FLIGHT: finish the outstanding transaction first")
	ErrJournal    = errors.New("UNSETTLED_STATE: inspect the transfer journal before recovery")
	ErrSuperseded = errors.New("SUPERSEDED: the owning incarnation was retired by a reclaim or a fork")
)

// Reasons of a source abort.
const (
	reasonSettledLocally = "owner settled locally"
	ReasonPeerConfirmed  = "peer confirmed"
)

// Begin binds the authenticated remote peer and both incarnations. Role
// always describes the local slot, even on a pull initiated by the receiver.
type Begin struct {
	Env         string `json:"env"`
	SrcSlot     string `json:"src_slot"`
	DstSlot     string `json:"dst_slot"`
	Peer        string `json:"peer"`
	Role        string `json:"role"`
	Epoch       uint64 `json:"epoch"`
	Predecessor string `json:"predecessor_grant"`
	Nonce       string `json:"nonce"`
}

// SourceIntent binds the choices that cannot be reconstructed from a closed gate.
type SourceIntent struct {
	Scope   string             `json:"scope_sha256"`
	Waivers []zapstate.Handoff `json:"waivers,omitempty"`
}

type Record struct {
	Intent             *SourceIntent `json:"intent,omitempty"`
	Reclaimed          *Reclaimed    `json:"reclaimed,omitempty"`
	PullHello          string        `json:"pull_hello,omitempty"`
	At                 time.Time     `json:"at,omitzero"`
	Prior              *zapgate.Gate `json:"prior,omitempty"`
	Plan               string        `json:"plan,omitempty"`
	Phase              string        `json:"phase"`
	Begin              *Begin        `json:"begin,omitempty"`
	Digest             string        `json:"digest,omitempty"`
	Nonce              string        `json:"nonce,omitempty"`
	GrantHash          string        `json:"grant_hash,omitempty"`
	Epoch              uint64        `json:"epoch,omitempty"`
	Reason             string        `json:"reason,omitempty"`
	ReclaimFirst       time.Time     `json:"reclaim_first_at,omitzero"`
	ReclaimIncarnation string        `json:"reclaim_incarnation,omitempty"`
	ReclaimPriorState  string        `json:"reclaim_prior_state,omitempty"`
	ReclaimPriorReason string        `json:"reclaim_prior_reason,omitempty"`
}

func hexID(s string, n int) bool {
	return len(s) == n && strings.Trim(s, "0123456789abcdef") == ""
}
func label(s string) bool {
	return s != "" && len(s) <= 255 && utf8.ValidString(s) && !strings.ContainsAny(s, "\x00\r\n")
}
func opposite(role string) string {
	switch role {
	case Source:
		return Destination
	case Destination:
		return Source
	}
	return ""
}
func (b Begin) valid() bool {
	return label(b.Env) && label(b.Peer) && label(b.SrcSlot) && label(b.DstSlot) && b.SrcSlot != b.DstSlot &&
		opposite(b.Role) != "" && b.Epoch > 0 && hexID(b.Predecessor, 64) && hexID(b.Nonce, 32)
}
func (b Begin) local() string {
	if b.Role == Source {
		return b.SrcSlot
	}
	return b.DstSlot
}
func (b Begin) remote() string {
	if b.Role == Source {
		return b.DstSlot
	}
	return b.SrcSlot
}

// GrantDigest is identical at both ends. Peer and local role differ by
// perspective and are already bound through the two slot incarnations.
func GrantDigest(tx string, b Begin, p Prepared) string {
	raw, _ := json.Marshal([]any{"amq-zap-grant-v1", tx, b.Env, b.SrcSlot, b.DstSlot, b.Epoch, b.Predecessor, b.Nonce, p.Digest, p.Nonce})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type state struct {
	prior      *zapgate.Gate
	plan       string
	generation uint64
	fence      uint64 // Gate generation that the recorded fence takes; zero without a fence.
	tx         string
	begin      Begin
	phase      string
	digest     string
	prepared   Prepared
	records    []Record
	priorGate  *zapgate.Gate
}

// closingFence reports whether g is the gate of this transaction's own fence
// before it finished waiting for the admitted operations.
func (s *state) closingFence(g zapgate.Gate) bool {
	return s.fence != 0 && g.Generation == s.fence && g.State == zapgate.StateClosing && g.Reason == zapgate.ReasonTransferFence
}

// settledLocally reports whether the owner ended this push here and the other
// computer has not confirmed it yet. The caller of a pull settles its own side.
func (s *state) settledLocally() bool {
	return s.phase == "aborted" && s.begin.Role == Source && s.records[0].PullHello == "" && s.records[len(s.records)-1].Reason == reasonSettledLocally
}

// cancelled reports whether this computer has the durable end of a transfer that
// never got a grant. Such a transfer binds nothing: it does not fix the peer and
// it is no history of the slot. A stopped or uncertain transfer is not cancelled.
func (s *state) cancelled() bool { return s.phase == "aborted" }

func (s *state) terminal() bool {
	return s.phase == "acked" || s.phase == "aborted" || s.phase == "active" || s.phase == "superseded"
}

// advance validates the exact shape of each step. On the destination,
// granted records receipt of the verified grant before installation starts.
func (s *state) advance(r Record) error {
	if !r.At.IsZero() && r.At.Location() != time.UTC {
		return ErrConflict
	}
	expected := Record{Phase: r.Phase, At: r.At}
	src := s.begin.Role == Source
	switch r.Phase {
	case "begin":
		if s.phase != "" || r.Begin == nil || !r.Begin.valid() {
			return ErrConflict
		}
		if r.PullHello != "" {
			if !hexID(r.PullHello, 64) || r.Begin.Role == Destination && (r.Prior == nil || r.Prior.Reason != zapgate.ReasonSurrendered) {
				return ErrConflict
			}
			expected.PullHello = r.PullHello
		}
		expected.Begin = r.Begin
		if r.Begin.Role == Destination {
			if r.Prior == nil || r.Prior.Env != r.Begin.Env || r.Prior.Incarnation != r.Begin.local() || !validPrior(*r.Prior) {
				return ErrConflict
			}
			expected.Prior = r.Prior
		}
	case "fenced":
		if !src || s.phase != "begin" {
			return ErrConflict
		}
		if r.Intent != nil {
			// Leave room for the remaining records in the bounded journal.
			raw, err := json.Marshal(r.Intent)
			if err != nil || len(raw) > maxJournalBytes/4 || !hexID(r.Intent.Scope, 64) {
				return ErrConflict
			}
			for _, w := range r.Intent.Waivers {
				if !label(w.Seat) || !label(w.Root) || w.ID != "" || !w.Waived {
					return ErrConflict
				}
			}
			expected.Intent = r.Intent
		}
	case "sealed":
		if !src || s.phase != "fenced" || !hexID(r.Digest, 64) {
			return ErrConflict
		}
		expected.Digest = r.Digest
	case "prepared":
		if (src && (s.phase != "sealed" || r.Digest != s.digest)) || (!src && s.phase != "begin") ||
			!hexID(r.Digest, 64) || !hexID(r.Nonce, 32) || r.Nonce == s.begin.Nonce {
			return ErrConflict
		}
		expected.Digest, expected.Nonce = r.Digest, r.Nonce
		if !src {
			if !hexID(r.Plan, 64) {
				return ErrConflict
			}
			expected.Plan = r.Plan
		}
	case "granted":
		if s.phase != "prepared" {
			return ErrConflict
		}
		expected.GrantHash = GrantDigest(s.tx, s.begin, s.prepared)
	case "active":
		if src || s.phase != "granted" || r.At.IsZero() || r.At.Location() != time.UTC {
			return ErrConflict
		}
		expected.Epoch = s.begin.Epoch
		expected.At = r.At
	case "acked":
		if !src || s.phase != "granted" {
			return ErrConflict
		}
	case "aborting":
		// An open gate is not evidence that the destination released its reservation.
		if !src || (s.phase != "begin" && s.phase != "fenced" && s.phase != "sealed" && s.phase != "prepared") {
			return ErrConflict
		}
	case "aborted":
		// A computer that comes back can still confirm a local settlement.
		confirmed := s.settledLocally() && r.Reason == ReasonPeerConfirmed
		if s.phase == "" || s.phase == "granted" || s.terminal() && !confirmed || !label(r.Reason) {
			return ErrConflict
		}
		expected.Reason = r.Reason
	case "superseded":
		if s.phase == "" || s.phase == "superseded" || r.Reason != "reclaim" || r.At.IsZero() || r.At.Location() != time.UTC || r.ReclaimFirst.IsZero() || r.ReclaimFirst.Location() != time.UTC || !hexID(r.ReclaimIncarnation, 32) || r.ReclaimIncarnation == s.begin.local() {
			return ErrConflict
		}
		if a := r.Reclaimed; a != nil {
			if !s.lostOwner(zapgate.Gate{State: r.ReclaimPriorState, Reason: r.ReclaimPriorReason}) || *a != s.attestation(a.NewEnv, a.GateGrant) || a.NewEnv != "" && (a.NewEnv == a.Env || !label(a.NewEnv) || r.At != r.ReclaimFirst) || a.GateGrant != "" && !hexID(a.GateGrant, 64) {
				return ErrConflict
			}
			expected.Reclaimed = a
		}
		expected.Reason, expected.At, expected.ReclaimFirst, expected.ReclaimIncarnation = r.Reason, r.At, r.ReclaimFirst, r.ReclaimIncarnation
		expected.ReclaimPriorState, expected.ReclaimPriorReason = r.ReclaimPriorState, r.ReclaimPriorReason
		if r.ReclaimPriorState != zapgate.StateClosed || (r.ReclaimPriorReason != zapgate.ReasonTransferFence && r.ReclaimPriorReason != zapgate.ReasonSurrendered) {
			return ErrConflict
		}
	default:
		return ErrConflict
	}
	if r != expected {
		return ErrConflict
	}
	if r.Begin != nil {
		s.begin = *r.Begin
		s.prior = r.Prior
	}
	if r.Digest != "" {
		s.digest = r.Digest
	}
	if r.Phase == "prepared" {
		s.plan = r.Plan
		s.prepared = Prepared{Tx: s.tx, Digest: r.Digest, Nonce: r.Nonce}
	}
	s.records = append(s.records, r)
	if r.Phase == "superseded" {
		g := zapgate.Gate{State: r.ReclaimPriorState, Reason: r.ReclaimPriorReason, Generation: s.generation, Env: s.begin.Env, Incarnation: s.begin.local()}
		if r.Reclaimed != nil {
			g.GrantHash = r.Reclaimed.GateGrant
		}
		s.priorGate = &g
	}
	s.phase = r.Phase
	return nil
}

type View struct {
	PullCaller string `json:"pull_caller,omitempty"`
	Pull       bool   `json:"pull,omitempty"`
	Plan       string `json:"plan,omitempty"`
	Tx         string `json:"tx"`
	Phase      string `json:"phase"`
	Next       string `json:"next"`
	Role       string `json:"role"`
	Digest     string `json:"digest,omitempty"`
	Gate       string `json:"gate"`
	Epoch      uint64 `json:"epoch"`
}

func (v View) CanAbort() bool {
	return v.Role == Source && (v.Phase == "begin" || v.Phase == "fenced" || v.Phase == "sealed" || v.Phase == "prepared") && v.Next != "inspect"
}

func (s state) view(g zapgate.Gate) View {
	v := s.localView(g)
	// The pull caller owns the reconnect. Terminal gate cleanup stays local.
	if v.Pull && v.Role == Source && !s.terminal() && v.Next != "inspect" {
		v.PullCaller = s.begin.Peer
		if s.phase != "aborting" {
			v.Next = "recover-on-peer"
		}
	}
	return v
}

func (s state) localView(g zapgate.Gate) View {
	v := View{Pull: len(s.records) > 0 && s.records[0].PullHello != "", Plan: s.plan, Tx: s.tx, Phase: s.phase, Role: s.begin.Role, Epoch: s.begin.Epoch, Digest: s.digest, Gate: g.State, Next: "inspect"}
	if s.prior != nil {
		if s.phase == "aborted" && g == *s.prior {
			v.Next = "none"
			return v
		}
		if s.phase == "begin" && (g == *s.prior || s.openDestination(g) || g.State == zapgate.StateClosing && g.Reason == zapgate.ReasonTransferFence) {
			v.Next = "fence"
			return v
		}
	}
	switch s.phase {
	case "aborting":
		if g.State == zapgate.StateOpen && g.Reason == "" && g.Generation >= s.generation || g.Generation == s.generation && g.Reason == zapgate.ReasonTransferFence {
			v.Next = "abort"
		}
		return v
	case "active", "acked", "aborted":
		// Terminal evidence is written before the gate effect. On an
		// unchanged fence we cannot infer that the effect completed.
		if g.Generation > s.generation || (g.Generation == s.generation && (g.State == zapgate.StateOpen && s.phase == "aborted" && v.Role == Source || g.State == zapgate.StateClosed && g.Reason == zapgate.ReasonSurrendered && s.phase == "acked")) {
			v.Next = "none"
		}
		return v
	case "begin", "fenced":
		if s.begin.Role == Source && (g.State == zapgate.StateOpen || g.State == zapgate.StateClosing && g.Reason == zapgate.ReasonTransferFence) {
			v.Next = "fence"
			if s.phase == "begin" && g.State == zapgate.StateOpen {
				v.Next = "hello"
			} else if g.State == zapgate.StateOpen && g.Generation != s.generation {
				v.Next = "abort" // FenceSource accepts only the recorded open gate.
			}
		}
	}
	if g.State != zapgate.StateClosed || g.Reason != zapgate.ReasonTransferFence {
		return v
	}
	switch s.phase {
	case "begin":
		if v.Role == Source {
			v.Next = "hello"
		} else {
			v.Next = "prepare"
		}
	case "fenced":
		v.Next = "seal"
	case "sealed":
		v.Next = "prepare"
	case "prepared":
		if v.Role == Source {
			v.Next = "grant"
		} else {
			v.Next = "await-grant"
		}
	case "granted":
		if v.Role == Source {
			v.Next = "replay-grant"
		} else {
			v.Next = "activate"
		}
	}
	return v
}

// ValidTx reports whether tx is a canonical transaction identifier.
func ValidTx(tx string) bool { return hexID(tx, 32) }
