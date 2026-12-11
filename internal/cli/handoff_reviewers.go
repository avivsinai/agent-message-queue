package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board"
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
func (h *handoff) resolveReviewer(root *fsq.DeliveryRoot, sourceSession string) error {
	pool, err := readReviewerPool(root)
	if err != nil {
		return WithExitCode(ExitActionRequired, err)
	}
	if !pool.present {
		if h.reviewer.Handle == "" {
			return UsageError("--to is required for a handoff without a configured reviewer pool")
		}
		return nil
	}
	found, ok, err := h.findSent(root, func(hdr format.Header) bool {
		ctx := handoffContext(hdr)
		return hdr.Kind == format.KindReviewRequest && ctx["commit"] == h.commit &&
			(h.bead != "" && ctx["bead"] == h.bead || h.bead == "" && ctx["request"] == h.request)
	})
	if err != nil {
		return err
	}
	if ok {
		reviewer, valid := recordedReviewer(found.Name, root, sourceSession)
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
		if !slices.Contains(pool.handles, h.reviewer.Handle) {
			return UsageError("reviewer %s is outside dispatch.reviewers: %s", h.reviewer.Handle, strings.Join(pool.handles, ", "))
		}
		model, err := h.reviewerCapacity(root, sourceSession)
		if err != nil {
			fmt.Fprintln(os.Stderr, "reviewer capacity warning:", err)
			return nil
		}
		reason := h.reviewerExclusion(model, sourceSession, h.reviewer.Handle)
		if reason != "" {
			fmt.Fprintf(os.Stderr, "reviewer capacity warning: %s: %s\n", h.reviewer.Handle, reason)
		} else if station := reviewerStation(model, sourceSession, h.reviewer.Handle); station != nil {
			fmt.Fprintf(os.Stderr, "reviewer capacity warning: %s: %d open review obligations\n", h.reviewer.Handle, model.OpenReviews(*station))
		}
		return nil
	}
	model, err := h.reviewerCapacity(root, sourceSession)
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
		reason := ""
		switch {
		case handle == h.me:
			reason = "builder"
		case participantLabel(thread.Participant{Session: sourceSession, Handle: handle}) == h.requesterLabel || handle == h.requesterLabel:
			reason = "work requester"
		}
		if reason == "" {
			reason = h.reviewerExclusion(model, sourceSession, handle)
			if station := reviewerStation(model, sourceSession, handle); reason == "" && station != nil {
				eligible = append(eligible, candidate{reviewer: thread.Participant{Session: sourceSession, Handle: handle}, reviews: model.OpenReviews(*station)})
			}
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

func reviewerStation(model board.Model, session, handle string) *board.Station {
	for i := range model.Stations {
		if model.Stations[i].Session == session && model.Stations[i].Handle == handle {
			return &model.Stations[i]
		}
	}
	return nil
}

func (h *handoff) reviewerExclusion(model board.Model, sourceSession, handle string) string {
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
	case station.Dialog != nil && station.Dialog.State == "open" || station.State == board.StationDialog:
		return "blocking dialog: " + station.StateWhy
	case station.State == board.StationLimit:
		return "plan limit: " + station.StateWhy
	case !station.Wake.Live:
		return "no live wake: " + station.StateWhy
	case station.State == board.StationOff || station.State == board.StationUnknown:
		return "offline: " + station.StateWhy
	}
	return ""
}

func (h *handoff) reviewerCapacity(root *fsq.DeliveryRoot, sourceSession string) (board.Model, error) {
	base := root.Base()
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		return board.Model{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	home, err := amqhome.EnsureDir()
	if err != nil {
		return board.Model{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	host, err := readBoardHostID(filepath.Join(home, "board-host-id"))
	if err != nil {
		return board.Model{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	store, err := board.NewStore(base, identity, host)
	if err != nil {
		return board.Model{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	state, err := store.ReadView(ctx)
	if err != nil {
		return board.Model{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	now := time.Now().UTC()
	fresh := store.Freshness()
	if err := board.CheckFreshnessAt(state, board.DefaultConfig(), now, fresh); err != nil {
		return board.Model{}, WithExitCode(ExitActionRequired, fmt.Errorf("reviewer capacity: %w", err))
	}
	model := state.ProjectFresh(board.DefaultConfig(), now, "handoff", fresh)
	var amqSource *board.SourceView
	for i := range model.Sources {
		if model.Sources[i].Name == "amq" {
			amqSource = &model.Sources[i]
			break
		}
	}
	if amqSource == nil || amqSource.Status != board.StatusOK || amqSource.Partial || amqSource.ReadFailed || amqSource.ObservedAt.IsZero() || amqSource.ObservedAt.After(now) || now.Sub(amqSource.ObservedAt) > board.FreshnessWindow(board.DefaultConfig()) {
		return board.Model{}, WithExitCode(ExitActionRequired, errors.New("reviewer capacity: AMQ source evidence is missing, incomplete, or stale"))
	}
	return model, nil
}
