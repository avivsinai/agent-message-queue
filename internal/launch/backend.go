package launch

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Backend is the launcher contract from #480 v1.1 §6.
// Attach-or-recreate is an orchestration decision from Inspect evidence,
// never a backend method.
type Backend interface {
	Detect() DetectResult
	Create(CreateRequest) (CreateResult, error)
	Inspect(InspectRequest) (InspectResult, error)
	Close(CloseRequest) (CloseResult, error)
}

// BackendFocuser is the optional managed attach surface. It stays separate
// from the four-method backend floor: plan_only backends do not own resources,
// while a managed profile that declares CapFocus must implement this seam.
type BackendFocuser interface {
	Focus(FocusRequest) (FocusResult, error)
}

// BackendReclaimer is the optional recovery surface for a managed resource
// that may have been created before its authoritative binding was committed.
// It must inspect only the exact journal generation and must not mutate it.
type BackendReclaimer interface {
	Reclaim(ReclaimRequest) (ReclaimResult, error)
}

// BackendSeatRecoverer is implemented by a backend that can bring an exited
// seat of its own binding back. The backend owns its admission checks.
type BackendSeatRecoverer interface {
	// recoverBoundSeats reports whether result is final for this launch.
	recoverBoundSeats(in seatRecovery) bool
}

// BackendRestartAdopter is implemented by a backend whose layout keeps its
// identities across a restart of its server. Asked only for a binding of this
// host whose instance identity differs, it answers, changing nothing, whether
// the binding is the same layout on generation instance, and returns the
// binding moved to that generation or why it is not.
type BackendRestartAdopter interface {
	sameLayoutAfterRestart(request ReconcileRequest, binding BindingRecord, instance string) (BindingRecord, string, bool)
}

// BackendExitObserver is implemented by a backend that can prove that the
// program in a terminal of binding ended. It changes nothing. The answer maps
// a resource ID to the end of its program. A resource whose program is
// running, or whose state cannot be read, is absent from the answer.
type BackendExitObserver interface {
	endedPrograms(ctx context.Context, binding BindingRecord, resources []string) map[string]programEnd
}

type seatRecovery struct {
	request    ReconcileRequest
	lease      *Lease
	planned    []plannedAgent
	binding    BindingRecord
	detect     DetectResult
	selected   string
	attachSafe bool
	inspection InspectResult
	result     *ReconcileResult
}

type Capability string

const (
	// CapPlanOnly is the commands-backend floor: emit an executable plan,
	// never claim a managed terminal resource.
	CapPlanOnly Capability = "plan_only"
	// CapCreate is managed layout creation (writes a binding).
	CapCreate Capability = "create"
	// CapInspect means the backend can distinguish present from absent.
	CapInspect Capability = "inspect"
	// CapClose means the backend can dispose of a resource it owns.
	CapClose Capability = "close"
	// CapFocus means the backend can attach to a present layout.
	CapFocus Capability = "focus"
	// CapReclaim means the backend can prove the state of a journaled create.
	CapReclaim Capability = "reclaim"
)

type Outcome string

const (
	OutcomeCreated         Outcome = "created"
	OutcomeCommandsEmitted Outcome = "commands_emitted"
	OutcomeActionRequired  Outcome = "action_required"
	OutcomeUnsupported     Outcome = "unsupported"
	OutcomeWouldCreate     Outcome = "would_create"
	OutcomeWouldAttach     Outcome = "would_attach"
	OutcomeWouldRecover    Outcome = "would_recover"
	OutcomeNoAction        Outcome = "no_action"
	OutcomeAttached        Outcome = "attached"
	OutcomeRecovered       Outcome = "recovered"
	OutcomeClosed          Outcome = "closed"
	OutcomeWouldClose      Outcome = "would_close"
)

type InspectStatus string

const (
	InspectPresent InspectStatus = "present"
	InspectAbsent  InspectStatus = "absent"
	InspectUnknown InspectStatus = "unknown"
)

// Profile is the versioned static maximum envelope for one
// (backend, platform, version-range). Conformance graduates this identity;
// Detect reports the runtime subset separately so the envelope cannot shrink
// to dodge a failing test.
type Profile struct {
	Backend      string       `json:"backend"`
	Platform     string       `json:"platform"`
	VersionRange string       `json:"version_range"`
	Version      int          `json:"version"`
	Capabilities []Capability `json:"capabilities"`
}

func (p Profile) Identity() string {
	return fmt.Sprintf("%s/%s/v%d", p.Backend, p.Platform, p.Version)
}

func (p Profile) Has(c Capability) bool {
	return slices.Contains(p.Capabilities, c)
}

type Degradation struct {
	Capability Capability `json:"capability"`
	Reason     string     `json:"reason"`
}

type DetectResult struct {
	Available        bool          `json:"available"`
	Profile          Profile       `json:"profile"`
	HostIdentity     string        `json:"host_identity,omitempty"`
	InstanceIdentity string        `json:"instance_identity,omitempty"`
	Effective        []Capability  `json:"effective"`
	Degradations     []Degradation `json:"degradations,omitempty"`
	// machine and hostname are the current host identity evidence behind
	// HostIdentity, kept as distinct sources for compareHostIdentity. They are
	// never serialized.
	machine  string
	hostname string
}

// launcherUnsupported keeps the actual probe error with every unavailable
// capability so launcher_not_available can report why selection refused.
func launcherUnsupported(result *DetectResult, reason string) {
	result.Available = false
	result.Effective = nil
	result.Degradations = make([]Degradation, 0, len(result.Profile.Capabilities))
	for _, capability := range result.Profile.Capabilities {
		result.Degradations = append(result.Degradations, Degradation{Capability: capability, Reason: reason})
	}
}

// hostIdentity returns the current host identity evidence for comparison. The
// structured machine and host-name sources are preferred; a DetectResult that
// only carries the recorded HostIdentity (test fakes, deserialized results)
// falls back to classifying that value by its form.
func (d DetectResult) hostIdentity() hostIdentityValue {
	h := hostIdentityValue{machine: d.machine, hostname: d.hostname}
	if h.machine == "" && strings.HasPrefix(d.HostIdentity, machineIdentityPrefix) {
		h.machine = d.HostIdentity
	}
	if h.hostname == "" && d.HostIdentity != "" && !strings.HasPrefix(d.HostIdentity, machineIdentityPrefix) {
		h.hostname = d.HostIdentity
	}
	return h
}

func (d DetectResult) Validate() error {
	if d.Profile.Backend == "" || d.Profile.Platform == "" || d.Profile.Version < 1 {
		return fmt.Errorf("capability profile is incomplete")
	}
	if d.Profile.Identity() == "" {
		return fmt.Errorf("capability profile identity is empty")
	}
	seen := make(map[Capability]struct{}, len(d.Profile.Capabilities))
	for _, c := range d.Profile.Capabilities {
		if c == "" {
			return fmt.Errorf("empty capability in static profile")
		}
		if _, ok := seen[c]; ok {
			return fmt.Errorf("duplicate capability %q", c)
		}
		seen[c] = struct{}{}
	}
	for _, c := range d.Effective {
		if !d.Profile.Has(c) {
			return fmt.Errorf("effective capability %q is outside the static profile", c)
		}
	}
	for _, deg := range d.Degradations {
		if !d.Profile.Has(deg.Capability) {
			return fmt.Errorf("degradation %q is outside the static profile", deg.Capability)
		}
		if slices.Contains(d.Effective, deg.Capability) {
			return fmt.Errorf("degradation %q is still in the effective set", deg.Capability)
		}
		if deg.Reason == "" {
			return fmt.Errorf("degradation %q has no reason", deg.Capability)
		}
	}
	return nil
}

type CreateRequest struct {
	ProjectRoot string
	Session     string
	Plan        Plan
	// Titles is a display-only, in-memory map from seat handle to its AMQ title.
	// It is not part of launch trust or the persisted binding schema.
	Titles  map[string]string
	AMQPath string
	Root    *fsq.DeliveryRoot
	// InstanceIdentity is the backend generation the caller selected and, for
	// a journaled create, wrote into the journal. A backend that fences its
	// changes by generation creates nothing on another one. Empty means none.
	InstanceIdentity string
	// Placement is the caller-requested tuple. Nil preserves v0.61 Create.
	Placement *Placement
	// JoinBinding, when set, adds Plan agents into this owned session instead
	// of creating a new generation. Nil preserves create-from-absent.
	JoinBinding *BindingRecord
	// JoinRetry marks a join that an earlier attempt began: a terminal may exist
	// that JoinDeltas does not record.
	JoinRetry bool
	// JoinRearm validates and resets a reopened seat's ticket before the backend
	// creates its replacement resource. Nil requires no re-arm.
	JoinRearm func(string) error
	// JoinNeighbors are the panes beside the layout before the first attempt.
	JoinNeighbors []string
	// JoinDeltas records windows already added to JoinBinding so a retry can
	// skip them. JoinProgress is called after each added window is marked.
	JoinDeltas   []JoinDelta
	JoinProgress func(JoinDelta) error
	// PersistCandidate stores an exact managed binding before Create returns.
	// Backends use it as an immutable crash marker; nil means the caller does
	// not own a journaled create transaction.
	PersistCandidate func(BindingRecord) error
}

type EmittedCommand struct {
	Handle      string            `json:"handle"`
	Argv        []string          `json:"argv"`
	Cwd         string            `json:"cwd"`
	Env         map[string]string `json:"env,omitempty"`
	LaunchNonce string            `json:"launch_nonce,omitempty"`
	Line        string            `json:"line"`
}

type CreateResult struct {
	Outcome        Outcome `json:"outcome"`
	ActionRequired bool    `json:"action_required"`
	Profile        string  `json:"profile,omitempty"`
	// Binding is a managed backend's candidate runtime record. The
	// reconciliation engine is the only layer allowed to persist it under the
	// session lease. plan_only backends leave it empty.
	Binding BindingRecord `json:"binding,omitempty"`
	// NewWindow is runtime reporting context. The binding's effective
	// placement persists the same choice for recovery.
	NewWindow bool             `json:"-"`
	Commands  []EmittedCommand `json:"commands,omitempty"`
	Plan      []byte           `json:"plan,omitempty"`
	Reason    string           `json:"reason,omitempty"`
}

type InspectRequest struct {
	Binding BindingRecord
	Root    *fsq.DeliveryRoot
}

type InspectResult struct {
	Status         InspectStatus `json:"status"`
	Evidence       string        `json:"evidence"`
	ActionRequired bool          `json:"action_required"`
	// MissingSeats is empty unless the backend validated the binding,
	// nonce, and host/instance context, and the live inventory is a strict
	// subset of the bound fleet resources. Remedies derive only from that
	// observation; other unknown states leave it empty.
	MissingSeats []GhosttySeatEvidence `json:"missing_seats,omitempty"`
	// tmuxPanesDiffer marks an unknown layout whose tmux session or window is
	// the bound one, while its panes are not. Only then can the end of a missing
	// pane explain the difference.
	tmuxPanesDiffer bool
	// ghosttyUnbound names observed terminals without attributing ownership.
	ghosttyUnbound []string
	// ghosttyTabMissing marks a tab that left its bound window while its
	// terminals remain live elsewhere. Callers choose an operation-specific remedy.
	ghosttyTabMissing bool
	// ghosttyWindowMissing proves that the bound window no longer exists, so
	// moving the tab back to that window is not an available remedy.
	ghosttyWindowMissing bool
}

// GhosttySeatEvidence identifies a bound seat that is absent from Ghostty's
// inventory during a fully validated inspection.
type GhosttySeatEvidence struct {
	Handle   string `json:"handle"`
	TabGroup string `json:"tab_group"`
}

type CloseRequest struct {
	vacant  *vacantClose
	Binding BindingRecord
	Root    *fsq.DeliveryRoot
}

type CloseResult struct {
	Planned []string `json:"planned,omitempty"`
	Outcome Outcome  `json:"outcome"`
	Reason  string   `json:"reason,omitempty"`
	// Closed lists individually acknowledged calls. Outcome also covers the
	// final, backend-wide absence check.
	Refused []string `json:"refused,omitempty"`
	// Occupied is the subset of Refused whose terminals are proven occupied.
	Occupied []string `json:"occupied,omitempty"`
	Closed   []string `json:"closed,omitempty"`
	Absent   []string `json:"absent,omitempty"`
	// Uncertain identifies a call whose effect could not be confirmed.
	Uncertain    []string `json:"uncertain,omitempty"`
	NotAttempted []string `json:"not_attempted,omitempty"`
}

type FocusRequest struct {
	Binding     BindingRecord
	Root        *fsq.DeliveryRoot
	ProjectRoot string
	Session     string
	Interactive bool
	// ITermTab asks tmux, when no person's terminal can attach, to request
	// the attach in a new tab of the caller's iTerm window.
	ITermTab bool
}

type FocusResult struct {
	Outcome  Outcome `json:"outcome"`
	Reason   string  `json:"reason,omitempty"`
	Evidence string  `json:"evidence,omitempty"`
}

type ReclaimStatus string

const (
	ReclaimAbsent     ReclaimStatus = "absent"
	ReclaimAdoptable  ReclaimStatus = "adoptable"
	ReclaimIncomplete ReclaimStatus = "incomplete"
	ReclaimUnknown    ReclaimStatus = "unknown"
	ReclaimForeign    ReclaimStatus = "foreign"
)

type ReclaimRequest struct {
	Context context.Context
	Journal LaunchJournal
	Root    *fsq.DeliveryRoot
}

type ReclaimResult struct {
	Status    ReclaimStatus      `json:"status"`
	Evidence  string             `json:"evidence"`
	Resources []ResourceIdentity `json:"resources"`
	Binding   BindingRecord      `json:"binding,omitempty"`
	// ghosttyTabMissing carries the same terminal-live evidence as Inspect.
	ghosttyTabMissing bool
}

// DefinitePreCreateError means Create proved that it made no backend resource.
// All other Create errors are uncertain and retain the journal for recovery.
type DefinitePreCreateError struct{ Err error }

func (e *DefinitePreCreateError) Error() string {
	return fmt.Sprintf("create refused before resource creation: %v", e.Err)
}
func (e *DefinitePreCreateError) Unwrap() error { return e.Err }

// DefaultBackends is the production launcher map. Every CLI and public API
// entry must use this set so a new managed backend cannot be omitted from one
// facade.
func DefaultBackends() map[string]Backend {
	return map[string]Backend{
		LauncherCommands: Commands{},
		LauncherTMux:     NewTmuxBackend("tmux"),
		LauncherCMux:     NewCmuxBackend(""),
		LauncherGhostty:  NewGhosttyBackend(),
		LauncherRex:      NewRexBackend(""),
	}
}

// prependInsideSurfacePreference puts the in-surface launcher first: cmux,
// then Ghostty, then Rex. Selection requires Detect availability.
func prependInsideSurfacePreference(prefs []string) []string {
	if strings.TrimSpace(os.Getenv("CMUX_SURFACE_ID")) != "" {
		return prependLauncherPreference(prefs, LauncherCMux)
	}
	if strings.TrimSpace(os.Getenv("TERM_PROGRAM")) == "ghostty" {
		return prependLauncherPreference(prefs, LauncherGhostty)
	}
	if strings.TrimSpace(os.Getenv("TERM_PROGRAM")) == "rex" {
		return prependLauncherPreference(prefs, LauncherRex)
	}
	return prefs
}

func prependLauncherPreference(prefs []string, name string) []string {
	out := []string{name}
	for _, existing := range prefs {
		if existing != name {
			out = append(out, existing)
		}
	}
	return out
}
