package launch

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	PlacementTargetCurrentWindow = "current_window"
	PlacementTargetNewWindow     = "new_window"
	PlacementTargetSession       = "session"

	PlacementLayoutColumns = "columns"
	PlacementLayoutRows    = "rows"
	PlacementLayoutTiled   = "tiled"
	PlacementLayoutMain    = "main"

	PlacementUnsupportedReason = "placement_unsupported"
	PlacementFallbackReason    = "layout_fallback"
	maxPlacementStaggerMS      = 60_000
	maxLauncherPaneBytes       = 256
)

// Placement is the internal complete-tuple form of public PlacementV1.
// Backends consume this type directly.
type Placement struct {
	Target       string `json:"target"`
	Layout       string `json:"layout"`
	StaggerMS    int    `json:"stagger_ms,omitempty"`
	LauncherPane string `json:"launcher_pane,omitempty"`
	ConsultantNs []int  `json:"consultant_ns,omitempty"`
}

// ConsultantCount derives layout shape from config-carried identities.
func (p Placement) ConsultantCount() int {
	return len(p.ConsultantNs)
}

// PlacementPreview reports what the caller requested and what the backend will
// create. main may fall back to columns: the effective tuple is authoritative.
type PlacementPreview struct {
	Requested  *Placement `json:"requested,omitempty"`
	Effective  Placement  `json:"effective"`
	Supported  bool       `json:"supported"`
	ReasonCode string     `json:"reason_code,omitempty"`
}

func (p Placement) Validate() error {
	switch p.Layout {
	case PlacementLayoutMain:
		// The main layout lets the planner leave the target empty so the
		// project declaration can stay backend-neutral; ResolvePlacement
		// fills the backend's legacy default.
		if p.Target != "" && p.Target != PlacementTargetCurrentWindow &&
			p.Target != PlacementTargetNewWindow && p.Target != PlacementTargetSession {
			return fmt.Errorf("invalid placement target %q", p.Target)
		}
	default:
		switch p.Target {
		case PlacementTargetCurrentWindow, PlacementTargetNewWindow, PlacementTargetSession:
		default:
			return fmt.Errorf("invalid placement target %q", p.Target)
		}
	}
	switch p.Layout {
	case PlacementLayoutColumns, PlacementLayoutRows, PlacementLayoutTiled, PlacementLayoutMain:
	default:
		return fmt.Errorf("invalid placement layout %q", p.Layout)
	}
	if p.ConsultantCount() > 0 && p.Layout != PlacementLayoutMain {
		return fmt.Errorf("consultant layout requires the lead-row main layout")
	}
	seenConsultantNs := make(map[int]struct{}, len(p.ConsultantNs))
	for _, n := range p.ConsultantNs {
		if n < 1 {
			return fmt.Errorf("invalid consultant n %d", n)
		}
		if _, exists := seenConsultantNs[n]; exists {
			return fmt.Errorf("duplicate consultant n %d", n)
		}
		seenConsultantNs[n] = struct{}{}
	}
	if p.StaggerMS < 0 || p.StaggerMS > maxPlacementStaggerMS {
		return fmt.Errorf("stagger_ms must be between 0 and %d", maxPlacementStaggerMS)
	}
	if p.LauncherPane != "" {
		if p.Target != PlacementTargetCurrentWindow {
			return fmt.Errorf("launcher_pane is valid only with target %q", PlacementTargetCurrentWindow)
		}
		if !utf8.ValidString(p.LauncherPane) || strings.ContainsRune(p.LauncherPane, 0) ||
			len(p.LauncherPane) > maxLauncherPaneBytes {
			return fmt.Errorf("launcher_pane must be at most %d UTF-8 bytes without NUL", maxLauncherPaneBytes)
		}
	}
	return nil
}

// legacyPlacement is each backend's v0.61 omitted-placement behavior.
func legacyPlacement(backend string) Placement {
	switch backend {
	case LauncherTMux:
		return Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns}
	case LauncherCMux:
		return Placement{Target: PlacementTargetCurrentWindow, Layout: PlacementLayoutColumns}
	case LauncherGhostty, LauncherRex:
		return Placement{Target: PlacementTargetNewWindow, Layout: PlacementLayoutColumns}
	default:
		return Placement{Target: PlacementTargetSession, Layout: PlacementLayoutColumns}
	}
}

// placementSupported reports whether the backend can realize a concrete
// placement. main is not a tuple it can execute directly: ResolvePlacement
// handles it as the general value below.
func placementSupported(backend string, requested Placement) bool {
	if err := requested.Validate(); err != nil {
		return false
	}
	switch backend {
	case LauncherTMux:
		switch requested.Target {
		case PlacementTargetSession, PlacementTargetNewWindow:
			return requested.LauncherPane == "" && supportedTmuxLayout(requested.Layout)
		case PlacementTargetCurrentWindow:
			return tmuxPaneID(requested.LauncherPane) && supportedTmuxLayout(requested.Layout)
		}
	case LauncherGhostty:
		return requested.Target == PlacementTargetNewWindow &&
			requested.LauncherPane == "" &&
			(requested.Layout == PlacementLayoutColumns || requested.Layout == PlacementLayoutRows)
	case LauncherRex:
		// Rex creates the whole layout in one atomic call, so a stagger
		// between panes cannot be honored.
		if requested.Target == PlacementTargetCurrentWindow {
			if _, err := parseRexID(requested.LauncherPane, "block"); err != nil {
				return false
			}
		} else if requested.Target != PlacementTargetNewWindow || requested.LauncherPane != "" {
			return false
		}
		return requested.StaggerMS == 0 &&
			(requested.Layout == PlacementLayoutColumns || requested.Layout == PlacementLayoutRows)
	case LauncherCMux:
		return requested.Target == PlacementTargetCurrentWindow &&
			requested.LauncherPane == "" &&
			(requested.Layout == PlacementLayoutColumns || requested.Layout == PlacementLayoutRows)
	}
	return false
}

func ResolvePlacement(backend string, requested *Placement) (PlacementPreview, error) {
	if requested == nil {
		return PlacementPreview{Effective: legacyPlacement(backend), Supported: true}, nil
	}
	if err := requested.Validate(); err != nil {
		return PlacementPreview{}, err
	}
	preview := PlacementPreview{Requested: clonePlacement(requested), Effective: *requested}
	if requested.Layout == PlacementLayoutMain {
		// An empty target in the project declaration means "the backend's
		// legacy placement target" (session for tmux, new_window for Ghostty,
		// current_window for cmux).
		if preview.Effective.Target == "" {
			preview.Effective.Target = legacyPlacement(backend).Target
		}
		// main is the one placement that resolves against the real renderer.
		// Backends without the requested ratio keep their ordinary layout.
		switch {
		case backend == LauncherCMux || requested.ConsultantCount() > 0 && backend != LauncherTMux && backend != LauncherGhostty:
			preview.Effective.Layout = PlacementLayoutColumns
			preview.Effective.ConsultantNs = nil
			preview.ReasonCode = PlacementFallbackReason
			// The fallback changes only the effective layout. Requested retains
			// consultant identities for allocation history.
			preview.Supported = backend == LauncherCommands || placementSupported(backend, preview.Effective)
			if !preview.Supported {
				preview.ReasonCode = PlacementUnsupportedReason
			}
		case backend == LauncherGhostty && preview.Effective.Target == PlacementTargetNewWindow:
			preview.Supported = true
		case backend == LauncherRex && preview.Effective.Target == PlacementTargetNewWindow && requested.StaggerMS == 0:
			preview.Supported = true
		case backend == LauncherTMux && preview.Effective.Target != PlacementTargetCurrentWindow:
			// The first declared seat can only get the top pane in a window we
			// create. An existing current_window puts the launcher, not the
			// first seat, in that top slot by definition; refuse early so
			// Prepare and Create answer the same way.
			preview.Supported = true
		default:
			preview.Supported = false
			preview.ReasonCode = PlacementUnsupportedReason
		}
		return preview, nil
	}
	preview.Supported = placementSupported(backend, *requested)
	if !preview.Supported {
		preview.ReasonCode = PlacementUnsupportedReason
	}
	return preview, nil
}

// launcherPaneFinder is a backend that places a layout beside the pane its
// caller runs in, and can name that pane.
type launcherPaneFinder interface {
	launcherPane() (string, error)
}

// wantsLauncherPane reports a current_window placement that names no pane,
// which is how a project declaration asks for it.
func wantsLauncherPane(p *Placement) bool {
	return p != nil && p.Target == PlacementTargetCurrentWindow && p.LauncherPane == ""
}

// withLauncherPane returns the placement with its launcher pane set.
func withLauncherPane(p *Placement, pane string) *Placement {
	placed := clonePlacement(p)
	placed.LauncherPane = pane
	return placed
}

// admitCreatePlacement completes a declared current_window placement with the
// launcher pane and refuses a placement the backend cannot realize. A create
// calls it before it writes anything, so a refusal leaves no journal, ticket
// or terminal. A resume runs wherever its caller is, so it never chooses the
// pane.
func admitCreatePlacement(request ReconcileRequest, backendName string, backend Backend) (*Placement, error) {
	placement := request.Placement
	if finder, ok := backend.(launcherPaneFinder); ok && wantsLauncherPane(placement) {
		if request.ResumeOnly {
			return nil, errors.New("a resume does not choose the launcher pane; run amq launch in the pane to open the team beside")
		}
		pane, err := finder.launcherPane()
		if err != nil {
			return nil, err
		}
		placement = withLauncherPane(placement, pane)
	}
	if placement == nil || backendName == LauncherCommands && request.Config.HasConsultants() {
		return placement, nil
	}
	preview, err := ResolvePlacement(backendName, placement)
	if err != nil {
		return nil, err
	}
	if !preview.Supported {
		return nil, fmt.Errorf("%s cannot place target %s with layout %s", backendName, preview.Effective.Target, preview.Effective.Layout)
	}
	return placement, nil
}

// withRecordedLauncherPane completes a placement that names no pane from the
// one a journal or binding recorded for the same target, so a retry or a join
// stays in the recorded window whichever pane runs it.
func withRecordedLauncherPane(p *Placement, recorded PlacementPreview) *Placement {
	if !wantsLauncherPane(p) || recorded.Requested == nil || recorded.Requested.Target != PlacementTargetCurrentWindow {
		return p
	}
	return withLauncherPane(p, recorded.Requested.LauncherPane)
}

func clonePlacement(p *Placement) *Placement {
	if p == nil {
		return nil
	}
	copied := *p
	copied.ConsultantNs = slices.Clone(p.ConsultantNs)
	return &copied
}

func supportedTmuxLayout(layout string) bool {
	return layout == PlacementLayoutColumns || layout == PlacementLayoutRows || layout == PlacementLayoutTiled
}

func tmuxPaneID(pane string) bool {
	return tmuxObjectID(pane, '%')
}

func tmuxObjectID(pane string, prefix byte) bool {
	if len(pane) < 2 || pane[0] != prefix {
		return false
	}
	for _, r := range pane[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func tmuxSelectLayout(layout string) string {
	switch layout {
	case PlacementLayoutRows:
		return "even-vertical"
	case PlacementLayoutTiled:
		return "tiled"
	case PlacementLayoutMain:
		return "main-horizontal"
	default:
		return "even-horizontal"
	}
}

func tmuxSplitFlag(layout string) string {
	if layout == PlacementLayoutRows || layout == PlacementLayoutMain {
		return "-v"
	}
	return "-h"
}

func paneSplitDirection(layout string) string {
	if layout == PlacementLayoutRows {
		return "down"
	}
	return "right"
}

func placementError(reason string) error {
	return fmt.Errorf("%s", reason)
}

func resolveCreatePlacement(backend string, req CreateRequest) (PlacementPreview, error) {
	preview, err := ResolvePlacement(backend, req.Placement)
	if err != nil {
		return PlacementPreview{}, err
	}
	if req.Placement != nil && !preview.Supported && req.Placement.Layout != PlacementLayoutMain {
		return preview, placementError(PlacementUnsupportedReason)
	}
	if req.Placement != nil && req.Placement.Layout == PlacementLayoutMain && !preview.Supported {
		return preview, placementError(PlacementUnsupportedReason)
	}
	return preview, nil
}

func placementStaggerDuration(p *Placement) time.Duration {
	if p == nil || p.StaggerMS <= 0 {
		return 0
	}
	return time.Duration(p.StaggerMS) * time.Millisecond
}

func placementStaggerBudget(p *Placement, agents int, includeFirst bool) time.Duration {
	delay := placementStaggerDuration(p)
	if delay == 0 || agents <= 0 {
		return 0
	}
	n := agents - 1
	if includeFirst {
		n = agents
	}
	if n < 0 {
		return 0
	}
	return time.Duration(n) * delay
}

func journalLayoutTarget(journal LaunchJournal) string {
	if journal.Placement.Effective.Target != "" {
		return journal.Placement.Effective.Target
	}
	return PlacementTargetSession
}
