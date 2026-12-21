package cli

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// reviewerPool distinguishes an absent pool from a configured empty one.
type reviewerPool struct {
	handles []string
	present bool
}

func readReviewerPool(root *fsq.DeliveryRoot) (reviewerPool, error) {
	raw, err := root.ReadRegularNoFollow("meta/config.json")
	if errors.Is(err, os.ErrNotExist) {
		return reviewerPool{}, root.VerifyBase()
	}
	if err != nil {
		return reviewerPool{}, fmt.Errorf("read reviewer pool: %w", err)
	}
	cfg, err := format.ParseContextStrict(raw)
	if err != nil {
		return reviewerPool{}, fmt.Errorf("read reviewer pool: %w", err)
	}
	value, present := cfg["dispatch"]
	if !present {
		return reviewerPool{}, nil
	}
	settings, ok := value.(map[string]any)
	if !ok {
		return reviewerPool{}, fmt.Errorf("dispatch must be an object")
	}
	value, present = settings["reviewers"]
	if !present {
		return reviewerPool{}, nil
	}
	entries, ok := value.([]any)
	if !ok {
		return reviewerPool{}, fmt.Errorf("dispatch.reviewers must be a list of handles")
	}
	pool := reviewerPool{present: true}
	for _, entry := range entries {
		handle, ok := entry.(string)
		if !ok || fsq.ValidateHandle(handle) != nil || handle == reservedHumanHandle || slices.Contains(pool.handles, handle) {
			return reviewerPool{}, fmt.Errorf("dispatch.reviewers must contain unique, valid non-user handles")
		}
		pool.handles = append(pool.handles, handle)
	}
	return pool, nil
}

func recordedReviewer(name string, root *fsq.DeliveryRoot, sourceSession string) (thread.Participant, bool) {
	hdr, err := format.ReadHeaderFileRoot(root, name)
	if err != nil {
		return thread.Participant{}, false
	}
	if len(hdr.To) != 1 {
		return thread.Participant{}, false
	}
	handle := hdr.To[0]
	if fsq.ValidateHandle(handle) != nil {
		return thread.Participant{}, false
	}
	session := sourceSession
	if label, _ := handoffContext(hdr)["reviewer"].(string); label != "" {
		if _, suffix, ok := strings.Cut(label, "@"); ok {
			session = suffix
		}
	}
	return thread.Participant{Handle: handle, Session: session}, true
}

// resolveReviewer runs under the handoff lock. Retry selection precedes all
// capacity reads.
func (h *handoff) resolveReviewer(source, authority *fsq.DeliveryRoot, sourceSession string) error {
	pool, err := readReviewerPool(authority)
	if err != nil {
		return WithExitCode(ExitActionRequired, err)
	}
	if !pool.present {
		if h.reviewer.Handle == "" {
			return UsageError("--to is required for a handoff without a configured reviewer pool")
		}
		return nil
	}
	found, ok, err := h.findSent(source, func(hdr format.Header) bool {
		ctx := handoffContext(hdr)
		assignmentMatches := h.bead != "" && ctx["bead"] == h.bead || h.bead == "" && ctx["request"] == h.request
		requester, _ := ctx["requester"].(string)
		if hdr.Kind != format.KindReviewRequest || ctx["commit"] != h.commit ||
			!assignmentMatches || requester != h.requesterLabel {
			return false
		}
		return h.reviewer.Handle == "" || ctx["reviewer"] == participantLabel(h.reviewer)
	})
	if err != nil {
		return err
	}
	if ok {
		reviewer, valid := recordedReviewer(found.Name, source, sourceSession)
		if !valid {
			return fmt.Errorf("recorded handoff review %s has no valid reviewer", found.ID)
		}
		h.reviewer = reviewer
		return nil
	}
	if h.bead == "" && h.request == "" {
		return UsageError("--to is required for a handoff without an assignment or request")
	}
	if len(pool.handles) == 0 {
		return WithExitCode(ExitActionRequired, errors.New("no eligible reviewer: dispatch.reviewers is empty"))
	}
	if h.reviewer.Handle != "" {
		if h.reviewer.Project != "" || h.reviewer.Session != sourceSession {
			return UsageError("configured reviewer pool is local to session %q; --session and --project are unavailable", sourceSession)
		}
		if !slices.Contains(pool.handles, h.reviewer.Handle) {
			return UsageError("reviewer %s is outside dispatch.reviewers: %s", h.reviewer.Handle, strings.Join(pool.handles, ", "))
		}
		model, err := h.reviewerCapacity(authority, sourceSession)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reviewer capacity warning:", err)
			return nil
		}
		reason := h.reviewerExclusion(model, sourceSession, h.reviewer.Handle)
		if reason != "" {
			fmt.Fprintf(os.Stderr, "reviewer capacity warning: %s: %s\n", h.reviewer.Handle, reason)
		} else if station := reviewerStation(model, sourceSession, h.reviewer.Handle); station != nil {
			fmt.Fprintf(os.Stderr, "reviewer capacity warning: %s: %d open review obligations\n", h.reviewer.Handle, station.OpenReviews)
		}
		return nil
	}
	if h.reviewer.Project != "" || h.reviewer.Session != "" && h.reviewer.Session != sourceSession {
		return UsageError("automatic reviewer selection is local; omit --session and --project")
	}
	model, err := h.reviewerCapacity(authority, sourceSession)
	if err != nil {
		return err
	}
	type candidate struct {
		reviewer thread.Participant
		reviews  int
	}
	var eligible []candidate
	var exclusions []string
	for _, handle := range pool.handles {
		reason := h.reviewerExclusion(model, sourceSession, handle)
		if station := reviewerStation(model, sourceSession, handle); reason == "" && station != nil {
			eligible = append(eligible, candidate{reviewer: thread.Participant{Session: sourceSession, Handle: handle}, reviews: station.OpenReviews})
		}
		if reason != "" {
			exclusions = append(exclusions, fmt.Sprintf("%s: %s", handle, reason))
		}
	}
	for _, exclusion := range exclusions {
		fmt.Fprintln(os.Stderr, "reviewer exclusion:", exclusion)
	}
	if len(eligible) == 0 {
		return WithExitCode(ExitActionRequired, fmt.Errorf("no eligible reviewer; exclusions: %s", strings.Join(exclusions, "; ")))
	}
	slices.SortFunc(eligible, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.reviews, b.reviews), cmp.Compare(a.reviewer.Handle, b.reviewer.Handle))
	})
	for _, candidate := range eligible {
		fmt.Fprintf(os.Stderr, "eligible reviewer %s: %d open review obligations\n", candidate.reviewer.Handle, candidate.reviews)
	}
	h.reviewer = eligible[0].reviewer
	fmt.Fprintf(os.Stderr, "Selected reviewer %s: %d open review obligations.\n", participantLabel(h.reviewer), eligible[0].reviews)
	return nil
}

func reviewerStation(model boardcontract.ReviewerCapacityResponse, session, handle string) *boardcontract.ReviewerStation {
	for i := range model.Stations {
		if model.Stations[i].Session == session && model.Stations[i].Handle == handle {
			return &model.Stations[i]
		}
	}
	return nil
}

func (h *handoff) reviewerExclusion(model boardcontract.ReviewerCapacityResponse, sourceSession, handle string) string {
	switch {
	case handle == h.me:
		return "builder"
	case participantLabel(thread.Participant{Session: sourceSession, Handle: handle}) == h.requesterLabel || handle == h.requesterLabel:
		return "work requester"
	}
	station := reviewerStation(model, sourceSession, handle)
	switch {
	case station == nil:
		return "no current station; seat is dormant or offline"
	case station.DialogOpen || station.State == boardcontract.StationDialog:
		return "blocking dialog: " + station.StateWhy
	case station.State == boardcontract.StationLimit:
		return "plan limit: " + station.StateWhy
	case station.State == boardcontract.StationModelError:
		return "model error: " + station.StateWhy
	case station.State == boardcontract.StationStalled:
		return "stalled: " + station.StateWhy
	case !station.WakeLive:
		return "no live wake: " + station.StateWhy
	case station.State == boardcontract.StationOff || station.State == boardcontract.StationUnknown:
		return "offline: " + station.StateWhy
	}
	return ""
}

func (h *handoff) reviewerCapacity(authority *fsq.DeliveryRoot, sourceSession string) (boardcontract.ReviewerCapacityResponse, error) {
	identity, err := fsq.StableTreeIdentityInfo(authority.FileInfo())
	if err != nil {
		return boardcontract.ReviewerCapacityResponse{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	model, err := execQueryReviewerCapacity(authority.Base(), identity)
	if err != nil {
		return boardcontract.ReviewerCapacityResponse{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	if err := authority.VerifyBase(); err != nil {
		return boardcontract.ReviewerCapacityResponse{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	now := time.Now().UTC()
	if model.Stale || !model.AMQReady || model.AMQObservedAt.IsZero() || model.AMQObservedAt.After(now) {
		return boardcontract.ReviewerCapacityResponse{}, WithExitCode(ExitActionRequired, errors.New("reviewer capacity: AMQ source evidence is missing, incomplete, or stale"))
	}
	return model, nil
}
