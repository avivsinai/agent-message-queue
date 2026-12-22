package board

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

type scrubbedQueryError struct {
	msg   string
	cause error
}

func (e scrubbedQueryError) Error() string { return e.msg }
func (e scrubbedQueryError) Unwrap() error { return e.cause }

func isPathComponentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '-' || b == '.'
}

func isPathSeparatorByte(b byte) bool {
	return b == '/' || b == '\\' || b == os.PathSeparator
}

func scrubDirFromText(text, dir string) string {
	var out strings.Builder
	for i := 0; i < len(text); {
		rel := strings.Index(text[i:], dir)
		if rel < 0 {
			out.WriteString(text[i:])
			break
		}
		start := i + rel
		end := start + len(dir)
		// Do not match in the middle of a longer path prefix (e.g. /other/srv/q).
		if start > 0 && (isPathComponentChar(text[start-1]) || isPathSeparatorByte(text[start-1])) {
			out.WriteString(text[i : start+1])
			i = start + 1
			continue
		}
		if end < len(text) && isPathSeparatorByte(text[end]) {
			out.WriteString(text[i:start])
			i = end + 1
			continue
		}
		if end == len(text) || !isPathComponentChar(text[end]) {
			out.WriteString(text[i:start])
			out.WriteString("<root>")
			i = end
			continue
		}
		out.WriteString(text[i : start+1])
		i = start + 1
	}
	return out.String()
}

func scrubBoardQueryText(text, baseRoot, home string) string {
	candidates := make([]string, 0, 6)
	addCandidate := func(path string) {
		path = filepath.Clean(strings.TrimSpace(path))
		if path == "" || !filepath.IsAbs(path) {
			return
		}
		// Never scrub the filesystem root ("/" or "C:\").
		if filepath.Dir(path) == path {
			return
		}
		candidates = append(candidates, path)
	}
	addDir := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		if filepath.IsAbs(dir) {
			addCandidate(dir)
		}
		if abs, err := filepath.Abs(dir); err == nil {
			addCandidate(abs)
			if resolved, err := filepath.EvalSymlinks(abs); err == nil {
				addCandidate(resolved)
			}
		}
	}
	addDir(baseRoot)
	addDir(home)
	if userHome, err := os.UserHomeDir(); err == nil {
		addDir(userHome)
	}
	slices.SortFunc(candidates, func(a, b string) int {
		if len(b) != len(a) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	candidates = slices.Compact(candidates)
	for _, dir := range candidates {
		text = scrubDirFromText(text, dir)
	}
	return text
}

func scrubBoardQueryError(err error, baseRoot, home string) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	var walk func(error)
	walk = func(e error) {
		if e == nil {
			return
		}
		var pathErr *fs.PathError
		if errors.As(e, &pathErr) && pathErr != nil {
			replacement := pathErr.Op
			if pathErr.Err != nil {
				replacement = pathErr.Err.Error()
			}
			text = strings.ReplaceAll(text, pathErr.Error(), replacement)
		}
		if joined, ok := e.(interface{ Unwrap() []error }); ok {
			for _, child := range joined.Unwrap() {
				walk(child)
			}
			return
		}
		walk(errors.Unwrap(e))
	}
	walk(err)
	return scrubBoardQueryText(text, baseRoot, home)
}

func scrubBoardQueryWarnings(warnings []string, baseRoot, home string) []string {
	out := make([]string, len(warnings))
	for i, w := range warnings {
		out[i] = scrubBoardQueryText(w, baseRoot, home)
	}
	return out
}

func wrapScrubbedQueryError(prefix string, err error, baseRoot, home, fallbackHint string) error {
	msg := scrubBoardQueryError(err, baseRoot, home)
	full := msg
	if prefix != "" {
		full = prefix + ": " + msg
	}
	if fallbackHint != "" && !strings.Contains(msg, "amq-board") && !errors.Is(err, context.DeadlineExceeded) {
		full += "; " + fallbackHint
	}
	return scrubbedQueryError{msg: full, cause: err}
}

func readBoardHostIDFile(path, baseRoot, home string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", wrapScrubbedQueryError("board host identity", err, baseRoot, home, "run amq-board sync to initialize it")
	}
	identity := strings.TrimSpace(string(raw))
	decoded, err := hex.DecodeString(identity)
	if len(identity) != 32 || err != nil || len(decoded) != 16 {
		return "", errors.New("board host identity is corrupt; recovery required")
	}
	return identity, nil
}

func verifyBaseRootIdentity(baseRoot, expected string) (string, error) {
	identity, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return "", wrapScrubbedQueryError("board root identity", err, baseRoot, "", "")
	}
	if expected != "" && identity != expected {
		return "", errors.New("board root identity mismatch: root directory changed since open")
	}
	return identity, nil
}

func openVerifiedBoardView(ctx context.Context, baseRoot, expectedIdentity string) (Snapshot, Config, Freshness, string, error) {
	identity, err := verifyBaseRootIdentity(baseRoot, expectedIdentity)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, "", err
	}
	home, err := amqhome.Dir()
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, "", wrapScrubbedQueryError("resolve AMQ home", err, baseRoot, "", "")
	}
	host, err := readBoardHostIDFile(filepath.Join(home, "board-host-id"), baseRoot, home)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, home, fmt.Errorf("board host: %w", err)
	}
	store, err := NewStore(baseRoot, identity, host)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, home, wrapScrubbedQueryError("open board store", err, baseRoot, home, "")
	}
	cfg, warnings := LoadConfig(filepath.Join(home, ConfigFile), "")
	if len(warnings) > 0 {
		return Snapshot{}, Config{}, Freshness{}, home, fmt.Errorf("board config: %s", strings.Join(scrubBoardQueryWarnings(warnings, baseRoot, home), ", "))
	}
	s, err := store.ReadView(ctx)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, home, wrapScrubbedQueryError("read board publication", err, baseRoot, home, "refresh the board and retry")
	}
	if _, err := verifyBaseRootIdentity(baseRoot, identity); err != nil {
		return Snapshot{}, Config{}, Freshness{}, home, err
	}
	freshness := store.Freshness()
	if err := CheckFreshnessAt(s, cfg.Board, time.Now(), freshness); err != nil {
		return Snapshot{}, Config{}, Freshness{}, home, err
	}
	return s, cfg.Board, freshness, home, nil
}

// QueryCoordinator reads the published board view for baseRoot and resolves
// exactly one fresh, healthy coordinator route for amq.
func QueryCoordinator(ctx context.Context, baseRoot, expectedIdentity string) (boardcontract.CoordinatorResponse, error) {
	s, cfg, freshness, home, err := openVerifiedBoardView(ctx, baseRoot, expectedIdentity)
	if err != nil {
		return boardcontract.CoordinatorResponse{}, err
	}
	coordinator, count, err := PublishedCoordinator(s, cfg, time.Now(), "instruction", freshness)
	if err == nil {
		err = s.EvidenceError()
	}
	if err == nil && count != 1 {
		err = errors.New("no unique published coordinator")
	}
	if err != nil {
		return boardcontract.CoordinatorResponse{}, wrapScrubbedQueryError("", err, baseRoot, home, "")
	}
	return boardcontract.CoordinatorResponse{Schema: boardcontract.QuerySchemaV1, Coordinator: coordinator}, nil
}

// QueryReviewModels reads the published board view for baseRoot and evaluates
// source coverage plus ModelAt for each requested seat event.
func QueryReviewModels(ctx context.Context, baseRoot, expectedIdentity string, events []boardcontract.ReviewModelEvent) (boardcontract.ReviewModelsResponse, error) {
	s, _, _, _, err := openVerifiedBoardView(ctx, baseRoot, expectedIdentity)
	if err != nil {
		return boardcontract.ReviewModelsResponse{}, err
	}
	resp := boardcontract.ReviewModelsResponse{
		Schema:      boardcontract.QuerySchemaV1,
		SnapshotNow: s.Input.Now,
		Events:      make([]boardcontract.ReviewModelResult, len(events)),
	}
	for _, source := range s.Input.Results {
		if source.Name == "amq" {
			r := source.Result
			if r.Status == StatusOK && !r.ReadFailed && !r.Coverage.Partial() && r.AMQ != nil {
				resp.AMQComplete = true
				resp.AMQObservedAt = r.ObservedAt
			}
			break
		}
	}
	usageReady := s.Usage != nil && s.UsageState != UsageOff && s.Usage.HeldSince.IsZero() && len(s.Usage.Fleet) > 0
	var minWindow time.Time
	if usageReady {
		for _, row := range s.Usage.Fleet {
			if row.Partial {
				usageReady = false
				break
			}
			if minWindow.IsZero() || row.WindowTo.Before(minWindow) {
				minWindow = row.WindowTo
			}
		}
	}
	if usageReady {
		for _, account := range s.Usage.Accounts {
			if account.Partial || account.Unlisted || !account.Listed {
				usageReady = false
				break
			}
		}
	}
	resp.UsageReady = usageReady
	if usageReady {
		resp.UsageWindowMin = minWindow
	}
	for i, ev := range events {
		m := s.ModelAt(usage.RosterKey{Session: ev.Session, Handle: ev.Handle}, ev.At)
		resp.Events[i] = boardcontract.ReviewModelResult{
			Status: m.Status,
			Model:  m.Model,
			Reason: m.Reason,
		}
	}
	return resp, nil
}

// QueryReviewerCapacity reads the published board view for baseRoot and
// projects station readiness for automatic reviewer selection.
func QueryReviewerCapacity(ctx context.Context, baseRoot, expectedIdentity string) (boardcontract.ReviewerCapacityResponse, error) {
	s, cfg, freshness, home, err := openVerifiedBoardView(ctx, baseRoot, expectedIdentity)
	if err != nil {
		return boardcontract.ReviewerCapacityResponse{}, err
	}
	now := time.Now().UTC()
	model := s.ProjectCheck(cfg, now, freshness)
	if err := s.EvidenceError(); err != nil {
		return boardcontract.ReviewerCapacityResponse{}, wrapScrubbedQueryError("", err, baseRoot, home, "")
	}
	resp := boardcontract.ReviewerCapacityResponse{
		Schema:   boardcontract.QuerySchemaV1,
		Stale:    model.Stale,
		Stations: make([]boardcontract.ReviewerStation, 0, len(model.Stations)),
	}
	for i := range model.Sources {
		if model.Sources[i].Name == "amq" {
			src := model.Sources[i]
			resp.AMQReady = src.Status == StatusOK && !src.Partial && !src.ReadFailed && !src.ObservedAt.IsZero() && !src.ObservedAt.After(now)
			resp.AMQObservedAt = src.ObservedAt
			break
		}
	}
	for _, st := range model.Stations {
		resp.Stations = append(resp.Stations, boardcontract.ReviewerStation{
			Session:     st.Session,
			Handle:      st.Handle,
			State:       string(st.State),
			StateWhy:    st.StateWhy,
			DialogOpen:  st.Dialog != nil && st.Dialog.State == "open",
			WakeLive:    st.Wake.Live,
			OpenReviews: model.OpenReviews(st),
		})
	}
	return resp, nil
}

// QueryStaleSettled reads the published board request projection for baseRoot
// and selects stale-resolved obligations matching me/session/callerRoot/owedBy.
func QueryStaleSettled(ctx context.Context, baseRoot, expectedIdentity, me, session, callerRoot string, owedBy []string, dryRun bool) (boardcontract.StaleSettledResponse, error) {
	identity, err := verifyBaseRootIdentity(baseRoot, expectedIdentity)
	if err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	home, err := amqhome.Dir()
	if err != nil {
		return boardcontract.StaleSettledResponse{}, wrapScrubbedQueryError("resolve AMQ home", err, baseRoot, "", "")
	}
	hostID, err := readBoardHostIDFile(filepath.Join(home, "board-host-id"), baseRoot, home)
	if err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	store, err := NewStore(baseRoot, identity, hostID)
	if err != nil {
		return boardcontract.StaleSettledResponse{}, wrapScrubbedQueryError("open board store", err, baseRoot, home, "")
	}
	var snapshot Snapshot
	read := "verified publication"
	if dryRun {
		read = "request view"
		snapshot, err = store.ReadView(ctx)
	} else {
		snapshot, err = store.ReadPublication(ctx, Snapshot{})
	}
	if err != nil {
		return boardcontract.StaleSettledResponse{}, wrapScrubbedQueryError("read the board request projection ("+read+")", err, baseRoot, home, "run amq-board sync to refresh it")
	}
	if _, err := verifyBaseRootIdentity(baseRoot, identity); err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	now := time.Now().UTC()
	boardCfg := DefaultConfig()
	if loaded, warnings := LoadConfig(filepath.Join(home, ConfigFile), ""); len(warnings) == 0 {
		boardCfg = loaded.Board
	} else if !dryRun {
		return boardcontract.StaleSettledResponse{}, fmt.Errorf("board configuration cannot authorize settlement: %s", strings.Join(scrubBoardQueryWarnings(warnings, baseRoot, home), "; "))
	}
	if !dryRun {
		if err := CheckFreshnessAt(snapshot, boardCfg, now, store.Freshness()); err != nil {
			return boardcontract.StaleSettledResponse{}, fmt.Errorf("refuse stale-resolved settlement: %w", err)
		}
		if err := snapshot.EvidenceError(); err != nil {
			return boardcontract.StaleSettledResponse{}, wrapScrubbedQueryError("refuse stale-resolved settlement from unreadable board evidence", err, baseRoot, home, "run amq-board sync")
		}
	}
	selected := SettledRequests(snapshot.RequestViewWithConfig(boardCfg, now), me, session, callerRoot, owedBy)
	resp := boardcontract.StaleSettledResponse{
		Schema:     boardcontract.QuerySchemaV1,
		Candidates: make([]boardcontract.StaleSettledCandidate, 0, len(selected)),
	}
	for _, c := range selected {
		var settlement *boardcontract.Settlement
		if c.Settlement != nil {
			plan := *c.Settlement
			// Never emit a raw local root path on the public query boundary;
			// carry the opaque physical identity so amq verifies callerRoot.
			if plan.Root != "" {
				if rootID, idErr := fsq.StableTreeIdentity(plan.Root); idErr == nil {
					plan.RootIdentity = rootID
				}
			}
			plan.Root = ""
			settlement = &plan
		}
		resp.Candidates = append(resp.Candidates, boardcontract.StaleSettledCandidate{
			Thread:        c.Request.Message.Thread,
			Reason:        c.Reason,
			SettleCommand: c.Request.SettleCommand,
			SettleBy:      c.Request.SettleBy,
			Settlement:    settlement,
			NotYours:      c.NotYours,
		})
	}
	return resp, nil
}
