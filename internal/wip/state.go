// Package wip implements a pure, deterministic, self-learning dynamic WIP
// controller for multi-seat agent fleets.
//
// It separates per-seat execution load from shared board delivery inventory
// (adaptive CONWIP), detects congestion from right-censored queue waiting age
// against the fleet's own baseline (Kaplan–Meier + block-min baseline), fuses
// signals by weightless bottleneck attribution (max + argmax), and updates
// learned limits via completion-clocked AIMD with slow start on busy-time
// clocks. It has no external or repository-internal dependencies.
package wip

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
)

// StateVersion is the schema version persisted in wip-state.json.
const StateVersion = 1

// Internal dimensionless algorithm constants. None is a concurrency count
// and none scales with fleet size.
const (
	// WaitWindowCap is the rolling window size for Kaplan–Meier wait medians
	// and completed-wait baseline blocks.
	WaitWindowCap = 16

	// BaselineBlockCap is the number of completed blocks retained for the
	// rolling block-min wait baseline (16 × 8 = 128 completed waits).
	BaselineBlockCap = 8

	// GapRingCap is the maximum inter-evidence gaps retained per seat for
	// adaptive staleness horizon estimation (Q_95).
	GapRingCap = 64

	// MinSeatGapSamples is the minimum seat-local inter-evidence gaps needed
	// before a seat switches from the pooled fleet prior to its own horizon.
	MinSeatGapSamples = 16

	// ActiveTimeRingCap is the bounded history of task active durations used
	// for active-time ack weighting and per-seat response time.
	ActiveTimeRingCap = 64

	// ReworkSeatCap is the rolling submission window for per-seat rework rate.
	ReworkSeatCap = 16

	// ReworkFleetCap is the rolling submission window for fleet baseline rework.
	ReworkFleetCap = 128

	// MinReworkSamples is the minimum seat submissions required before rework
	// pressure can activate.
	MinReworkSamples = 4

	// SeenEventCap is the bounded deduplication ring for ack and wait IDs.
	SeenEventCap = 512

	// WilsonZ80 is the one-sided 80% standard normal quantile Φ⁻¹(0.80).
	WilsonZ80 = 0.8416212335729143

	// minAlpha and maxAlpha clamp aggressiveness strictly inside (0, 1) so
	// multiplicative congestion cuts always fire even at the max preset.
	minAlpha = 0.05
	maxAlpha = 0.95

	// minWaitFloor prevents zero-duration uncontended waits from degenerating
	// the utilization ratio 1 - B/q when no observation cadence is supplied.
	minWaitFloor = time.Second
)

// Profile selects the fleet's single aggressiveness lever.
type Profile string

const (
	// ProfileSteady runs tightest resources near 50% utilization (2× wait tolerance).
	ProfileSteady Profile = "steady"
	// ProfileAggressive is the default preset: ~75% utilization (4× wait tolerance).
	ProfileAggressive Profile = "aggressive"
	// ProfileMax pushes utilization near 90% (10× wait tolerance) while still cutting on overload.
	ProfileMax Profile = "max"
)

// ParseProfile parses a configured aggressiveness value. An empty string selects
// ProfileAggressive. Unrecognized values return ProfileAggressive alongside a
// non-nil error so callers can warn without failing closed.
func ParseProfile(raw string) (Profile, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", string(ProfileAggressive):
		return ProfileAggressive, nil
	case string(ProfileSteady):
		return ProfileSteady, nil
	case string(ProfileMax):
		return ProfileMax, nil
	default:
		return ProfileAggressive, fmt.Errorf("unknown wip aggressiveness %q (want steady, aggressive, or max)", raw)
	}
}

// Alpha returns the normalized utilization target α ∈ (0, 1) for p.
func (p Profile) Alpha() float64 {
	switch p {
	case ProfileSteady:
		return 0.50
	case ProfileMax:
		return 0.90
	default:
		return 0.75
	}
}

// Normalized returns a valid Profile, defaulting empty or unknown values to ProfileAggressive.
func (p Profile) Normalized() Profile {
	switch p {
	case ProfileSteady, ProfileAggressive, ProfileMax:
		return p
	default:
		return ProfileAggressive
	}
}

// WorkClass is the controller's accounting classification of one board item.
type WorkClass string

const (
	ClassActive   WorkClass = "active"   // seat load +1, board WIP +1
	ClassDrain    WorkClass = "drain"    // owing seat load +1, board WIP +0
	ClassWaiting  WorkClass = "waiting"  // author seat load +0, board WIP +1
	ClassParked   WorkClass = "parked"   // blocked/human/external: 0 / 0
	ClassPaused   WorkClass = "paused"   // owner seat dark/offline: 0 / 0
	ClassStale    WorkClass = "stale"    // owner live, age > H_s: 0 / 0, raises overcommit
	ClassZombie   WorkClass = "zombie"   // age > 2*H_s or merged-PR-open-bead: 0 / 0
	ClassExcluded WorkClass = "excluded" // human owner or epic: 0 / 0
)

// WorkKind describes the kind of work being requested at admission time.
type WorkKind string

const (
	WorkBuild   WorkKind = "build"
	WorkReview  WorkKind = "review"
	WorkMerge   WorkKind = "merge"
	WorkRework  WorkKind = "rework"
	WorkUnblock WorkKind = "unblock"
)

// IsDrain reports whether k is drain duty that relieves downstream inventory
// and is never gated by WIP limits.
func (k WorkKind) IsDrain() bool {
	switch k {
	case WorkReview, WorkMerge, WorkRework, WorkUnblock:
		return true
	default:
		return false
	}
}

// WaitKind identifies a waiting queue tracked by Kaplan–Meier + block-min baseline.
type WaitKind string

const (
	WaitReview WaitKind = "review_wait"
	WaitMerge  WaitKind = "merge_wait"
	WaitWake   WaitKind = "wake_wait"
)

// SignalKind identifies a normalized pressure signal contributing to bottleneck fusion.
type SignalKind string

const (
	SignalNone       SignalKind = ""
	SignalReviewWait SignalKind = "review_wait"
	SignalMergeWait  SignalKind = "merge_wait"
	SignalWakeWait   SignalKind = "wake_wait"
	SignalStaleWork  SignalKind = "stale_work"
	SignalQuota      SignalKind = "quota"
	SignalRework     SignalKind = "rework"
	SignalExternal   SignalKind = "external"
)

// Phase is the operating phase of a seat or board scope.
type Phase string

const (
	PhaseStartup   Phase = "startup"
	PhaseOpen      Phase = "open"
	PhaseFull      Phase = "full"
	PhaseCongested Phase = "congested"
)

// AckKind distinguishes slow-start first-evidence acknowledgements from
// clean delivery/execution completions.
type AckKind string

const (
	AckFirstEvidence AckKind = "first_evidence"
	AckCompletion    AckKind = "completion"
)

// DurationRing is a bounded FIFO ring of time.Duration samples.
type DurationRing struct {
	Cap    int             `json:"cap"`
	Values []time.Duration `json:"values,omitempty"`
}

// BoolRing is a bounded FIFO ring of boolean outcome samples.
type BoolRing struct {
	Cap    int    `json:"cap"`
	Values []bool `json:"values,omitempty"`
}

// StringRing is a bounded FIFO ring used for deterministic event ID deduplication.
type StringRing struct {
	Cap    int      `json:"cap"`
	Values []string `json:"values,omitempty"`
}

// BlockMinBaseline tracks a rolling minimum of completed-block medians.
// Updates freeze during active congestion so stalled queues cannot normalize
// themselves into the baseline.
type BlockMinBaseline struct {
	BlockSize    int             `json:"block_size"`
	MaxBlocks    int             `json:"max_blocks"`
	CurrentBlock []time.Duration `json:"current_block,omitempty"`
	Blocks       []time.Duration `json:"blocks,omitempty"`
	ColdMin      time.Duration   `json:"cold_min,omitempty"`
}

// Limiter holds the path-dependent AIMD state for one scope (seat or board).
// Ssthresh == 0 represents +Inf (slow start) so State marshals cleanly to JSON.
type Limiter struct {
	W             float64       `json:"w"`
	Ssthresh      float64       `json:"ssthresh,omitempty"`
	Bound         bool          `json:"bound,omitempty"`
	LastCut       time.Duration `json:"last_cut,omitempty"`
	HasCut        bool          `json:"has_cut,omitempty"`
	Unconstrained bool          `json:"unconstrained,omitempty"`
}

// InSlowStart reports whether the limiter has not yet reached ssthresh.
func (l Limiter) InSlowStart() bool {
	return l.Ssthresh <= 0 || l.W < l.Ssthresh
}

// Target returns the integer concurrency/inventory target floor(W), floored at 1.
func (l Limiter) Target() int {
	if l.W < 1 {
		return 1
	}
	return int(math.Floor(l.W))
}

// QueuePersist tracks CoDel-style sojourn persistence on a scope's busy clock.
// A waiting queue triggers actionable congestion (x > 0) only after its raw
// pressure stays positive continuously for at least one baseline interval B_k.
type QueuePersist struct {
	Hot      bool          `json:"hot,omitempty"`
	HotSince time.Duration `json:"hot_since,omitempty"`
}

// SeatState holds durable per-seat clocks, limiter, and rolling histories.
type SeatState struct {
	Busy            time.Duration    `json:"busy,omitempty"`
	WasLive         bool             `json:"was_live,omitempty"`
	Limiter         Limiter          `json:"limiter"`
	EvidenceGaps    DurationRing     `json:"evidence_gaps,omitempty"`
	ActiveTimes     DurationRing     `json:"active_times,omitempty"`
	WakeWaits       DurationRing     `json:"wake_waits,omitempty"`
	WakeBaseline    BlockMinBaseline `json:"wake_baseline,omitempty"`
	WakePersist     QueuePersist     `json:"wake_persist,omitempty"`
	Rework          BoolRing         `json:"rework,omitempty"`
	LastCongested   map[string]bool  `json:"last_congested,omitempty"`
	StartupCredited StringRing       `json:"startup_credited,omitempty"`
}

// State is the small, JSON-serializable, path-dependent controller checkpoint.
type State struct {
	Version          int                     `json:"version"`
	LastAt           time.Time               `json:"last_at,omitempty"`
	Cursor           time.Time               `json:"cursor,omitempty"`
	Busy             time.Duration           `json:"busy,omitempty"`
	WasAnyLive       bool                    `json:"was_any_live,omitempty"`
	Board            Limiter                 `json:"board"`
	Seats            map[string]SeatState    `json:"seats,omitempty"`
	ReviewWaits      DurationRing            `json:"review_waits,omitempty"`
	ReviewBaseline   BlockMinBaseline        `json:"review_baseline,omitempty"`
	MergeWaits       DurationRing            `json:"merge_waits,omitempty"`
	MergeBaseline    BlockMinBaseline        `json:"merge_baseline,omitempty"`
	BoardActiveTimes DurationRing            `json:"board_active_times,omitempty"`
	FleetRework      BoolRing                `json:"fleet_rework,omitempty"`
	BoardCongested   map[string]bool         `json:"board_congested,omitempty"`
	BoardPersist     map[string]QueuePersist `json:"board_persist,omitempty"`
	SeenAcks         StringRing              `json:"seen_acks,omitempty"`
	SeenWaits        StringRing              `json:"seen_waits,omitempty"`
	SeenRework       StringRing              `json:"seen_rework,omitempty"`
}

// NewState initializes a fresh cold-start controller state.
// The board limiter starts unconstrained until the first shared friction.
func NewState() State {
	return State{
		Version: StateVersion,
		Board: Limiter{
			W:             1,
			Unconstrained: true,
		},
		Seats:            make(map[string]SeatState),
		ReviewWaits:      DurationRing{Cap: WaitWindowCap},
		ReviewBaseline:   NewBlockMinBaseline(),
		MergeWaits:       DurationRing{Cap: WaitWindowCap},
		MergeBaseline:    NewBlockMinBaseline(),
		BoardActiveTimes: DurationRing{Cap: ActiveTimeRingCap},
		FleetRework:      BoolRing{Cap: ReworkFleetCap},
		BoardCongested:   make(map[string]bool),
		BoardPersist:     make(map[string]QueuePersist),
		SeenAcks:         StringRing{Cap: SeenEventCap},
		SeenWaits:        StringRing{Cap: SeenEventCap},
		SeenRework:       StringRing{Cap: SeenEventCap},
	}
}

// Clone returns a deep copy of State so Step remains strictly pure.
func (s State) Clone() State {
	out := s
	if out.Version == 0 {
		out.Version = StateVersion
	}
	out.ReviewWaits = s.ReviewWaits.Clone(WaitWindowCap)
	out.ReviewBaseline = s.ReviewBaseline.Clone()
	out.MergeWaits = s.MergeWaits.Clone(WaitWindowCap)
	out.MergeBaseline = s.MergeBaseline.Clone()
	out.BoardActiveTimes = s.BoardActiveTimes.Clone(ActiveTimeRingCap)
	out.FleetRework = s.FleetRework.Clone(ReworkFleetCap)
	out.SeenAcks = s.SeenAcks.Clone(SeenEventCap)
	out.SeenWaits = s.SeenWaits.Clone(SeenEventCap)
	out.SeenRework = s.SeenRework.Clone(SeenEventCap)

	out.BoardCongested = make(map[string]bool, len(s.BoardCongested))
	for k, v := range s.BoardCongested {
		out.BoardCongested[k] = v
	}
	out.BoardPersist = make(map[string]QueuePersist, len(s.BoardPersist))
	for k, v := range s.BoardPersist {
		out.BoardPersist[k] = v
	}

	out.Seats = make(map[string]SeatState, len(s.Seats))
	for name, seat := range s.Seats {
		sc := seat
		sc.EvidenceGaps = seat.EvidenceGaps.Clone(GapRingCap)
		sc.ActiveTimes = seat.ActiveTimes.Clone(ActiveTimeRingCap)
		sc.WakeWaits = seat.WakeWaits.Clone(WaitWindowCap)
		sc.WakeBaseline = seat.WakeBaseline.Clone()
		sc.Rework = seat.Rework.Clone(ReworkSeatCap)
		sc.StartupCredited = seat.StartupCredited.Clone(SeenEventCap)
		sc.LastCongested = make(map[string]bool, len(seat.LastCongested))
		for k, v := range seat.LastCongested {
			sc.LastCongested[k] = v
		}
		out.Seats[name] = sc
	}
	return out
}

// MarshalState encodes State deterministically as JSON.
func MarshalState(s State) ([]byte, error) {
	if s.Version == 0 {
		s.Version = StateVersion
	}
	return json.Marshal(s)
}

// UnmarshalState decodes a persisted State and validates its version.
func UnmarshalState(data []byte) (State, error) {
	var s State
	if err := json.Unmarshal(data, &s); err != nil {
		return State{}, fmt.Errorf("unmarshal wip state: %w", err)
	}
	if s.Version != StateVersion {
		return State{}, fmt.Errorf("unsupported wip state version %d (want %d)", s.Version, StateVersion)
	}
	return s.Clone(), nil
}

// ItemObservation describes one visible work card for WIP classification and counting.
type ItemObservation struct {
	ID               string        `json:"id"`
	DeliveryRoot     string        `json:"delivery_root,omitempty"` // defaults to ID
	Owner            string        `json:"owner,omitempty"`
	DrainSeat        string        `json:"drain_seat,omitempty"` // seat owing drain work (defaults to Owner)
	IsHuman          bool          `json:"is_human,omitempty"`
	IsEpic           bool          `json:"is_epic,omitempty"`
	IsBlocked        bool          `json:"is_blocked,omitempty"`
	IsParked         bool          `json:"is_parked,omitempty"`
	IsDrain          bool          `json:"is_drain,omitempty"`
	IsWaiting        bool          `json:"is_waiting,omitempty"`
	MergedPROpenBead bool          `json:"merged_pr_open_bead,omitempty"`
	EvidenceAgeBusy  time.Duration `json:"evidence_age_busy,omitempty"` // age on owner seat's busy clock
}

// QuotaObservation carries raw account quota pacing telemetry for one seat.
// Leave nil when quota telemetry is absent; absent quota is neutral (-1).
type QuotaObservation struct {
	Used       float64       `json:"used"`
	Cap        float64       `json:"cap"`
	BurnPerSec float64       `json:"burn_per_sec"`
	ResetIn    time.Duration `json:"reset_in"`
	WindowName string        `json:"window_name,omitempty"` // e.g. "5h" or "weekly"
}

// ExternalPressure carries an optional generic pressure feed p ∈ [0, 1].
// Nil or expired feeds contribute neutral pressure (-1).
type ExternalPressure struct {
	Value      float64   `json:"value"`
	AsOf       time.Time `json:"as_of,omitempty"`
	ValidUntil time.Time `json:"valid_until,omitempty"`
	Label      string    `json:"label,omitempty"`
	Detail     string    `json:"detail,omitempty"`
}

// SeatObservation captures the snapshot facts for one seat.
type SeatObservation struct {
	Live             bool              `json:"live"`
	ConfirmedWorkers int               `json:"confirmed_workers,omitempty"`
	Active           int               `json:"active,omitempty"` // used when Observation.Items is empty
	Drain            int               `json:"drain,omitempty"`  // used when Observation.Items is empty
	Stale            int               `json:"stale,omitempty"`  // used when Observation.Items is empty
	CountedTaskIDs   []string          `json:"counted_task_ids,omitempty"`
	EvidenceGaps     []time.Duration   `json:"evidence_gaps,omitempty"` // newly observed inter-evidence gaps
	Quota            *QuotaObservation `json:"quota,omitempty"`
	External         *ExternalPressure `json:"external,omitempty"`
}

// WaitCompletion records a completed wait duration for baseline and KM windows.
type WaitCompletion struct {
	ID   string        `json:"id"`
	Kind WaitKind      `json:"kind"`
	Seat string        `json:"seat,omitempty"` // required for WaitWake
	Wait time.Duration `json:"wait"`
	At   time.Time     `json:"at,omitempty"`
}

// ActiveWait records a still-waiting (right-censored) request at its current age.
type ActiveWait struct {
	ID   string        `json:"id"`
	Kind WaitKind      `json:"kind"`
	Seat string        `json:"seat,omitempty"` // required for WaitWake
	Age  time.Duration `json:"age"`
}

// AckEvent records a startup first-evidence touch or a clean completion.
type AckEvent struct {
	ID         string        `json:"id"`
	TaskID     string        `json:"task_id,omitempty"`
	Seat       string        `json:"seat,omitempty"` // empty for board-only ack
	Board      bool          `json:"board,omitempty"`
	Kind       AckKind       `json:"kind"`
	ActiveTime time.Duration `json:"active_time,omitempty"`
	Forced     bool          `json:"forced,omitempty"` // --force-wip work earns no ack
	At         time.Time     `json:"at,omitempty"`
}

// ReworkEvent records one adjudicated delivery quality outcome for a seat.
type ReworkEvent struct {
	ID      string    `json:"id"`
	Seat    string    `json:"seat"`
	Bounced bool      `json:"bounced"`
	At      time.Time `json:"at,omitempty"`
}

// Observation is the pure snapshot input to Step.
type Observation struct {
	At              time.Time                  `json:"at"`
	Cadence         time.Duration              `json:"cadence,omitempty"` // optional snapshot cadence floor for wait baselines
	Seats           map[string]SeatObservation `json:"seats,omitempty"`
	Items           []ItemObservation          `json:"items,omitempty"`
	BoardWaiting    int                        `json:"board_waiting,omitempty"` // used when Items is empty
	BoardTaskIDs    []string                   `json:"board_task_ids,omitempty"`
	WaitCompletions []WaitCompletion           `json:"wait_completions,omitempty"`
	ActiveWaits     []ActiveWait               `json:"active_waits,omitempty"`
	Acks            []AckEvent                 `json:"acks,omitempty"`
	Rework          []ReworkEvent              `json:"rework,omitempty"`
	ExternalBoard   *ExternalPressure          `json:"external_board,omitempty"`
	ReadyQueueKnown bool                       `json:"ready_queue_known,omitempty"`
	ReadyQueueLen   int                        `json:"ready_queue_len,omitempty"`
}

// SignalReading holds one evaluated pressure signal with raw verifiable evidence.
type SignalReading struct {
	Signal    SignalKind    `json:"signal"`
	SubSignal string        `json:"sub_signal,omitempty"`
	Active    bool          `json:"active"`
	Pressure  float64       `json:"pressure"` // x ∈ [-1, 1]
	Observed  time.Duration `json:"observed,omitempty"`
	Baseline  time.Duration `json:"baseline,omitempty"`
	Util      float64       `json:"util,omitempty"`
	Detail    string        `json:"detail,omitempty"`
}

// Scope summarizes the current state, learned target, and bottleneck of one scope.
type Scope struct {
	Active         int             `json:"active"`
	Drain          int             `json:"drain,omitempty"`
	Waiting        int             `json:"waiting,omitempty"`
	Stale          int             `json:"stale,omitempty"`
	Target         int             `json:"target"`
	W              float64         `json:"w"`
	Headroom       int             `json:"headroom"`
	X              float64         `json:"x"`
	Phase          Phase           `json:"phase"`
	Live           bool            `json:"live"`
	Unconstrained  bool            `json:"unconstrained,omitempty"`
	QuotaExhausted bool            `json:"quota_exhausted,omitempty"`
	Horizon        time.Duration   `json:"horizon,omitempty"`
	Bottleneck     SignalReading   `json:"bottleneck"`
	Signals        []SignalReading `json:"signals,omitempty"`
	CountedTaskIDs []string        `json:"counted_task_ids,omitempty"`
	OldestWaitID   string          `json:"oldest_wait_id,omitempty"`
	OldestWaitAge  time.Duration   `json:"oldest_wait_age,omitempty"`
	OldestWaitKind WaitKind        `json:"oldest_wait_kind,omitempty"`
}

// LimitChange records a target adjustment made during Step for metrics/audit.
type LimitChange struct {
	Scope     string     `json:"scope"`     // "board" or "seat:<name>"
	Direction string     `json:"direction"` // "up" or "down"
	Signal    SignalKind `json:"signal,omitempty"`
	OldW      float64    `json:"old_w"`
	NewW      float64    `json:"new_w"`
}

// Decision is the published snapshot decision consumed by amq-board and amq dispatch.
type Decision struct {
	Version      int              `json:"version"`
	At           time.Time        `json:"at"`
	Profile      Profile          `json:"profile"`
	Alpha        float64          `json:"alpha"`
	Board        Scope            `json:"board"`
	Seats        map[string]Scope `json:"seats,omitempty"`
	Uncounted    map[string]int   `json:"uncounted,omitempty"`
	IdleSlots    int              `json:"idle_slots,omitempty"`
	LimitChanges []LimitChange    `json:"limit_changes,omitempty"`
}

// MarshalDecision encodes Decision as JSON.
func MarshalDecision(d Decision) ([]byte, error) {
	if d.Version == 0 {
		d.Version = StateVersion
	}
	return json.Marshal(d)
}

// UnmarshalDecision decodes a persisted Decision.
func UnmarshalDecision(data []byte) (Decision, error) {
	var d Decision
	if err := json.Unmarshal(data, &d); err != nil {
		return Decision{}, fmt.Errorf("unmarshal wip decision: %w", err)
	}
	if d.Version != StateVersion {
		return Decision{}, fmt.Errorf("unsupported wip decision version %d (want %d)", d.Version, StateVersion)
	}
	return d, nil
}
