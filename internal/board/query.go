package board

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/board/usage"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func readBoardHostIDFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New(PublicCommandDetail("board host identity", err) + "; run amq-board sync to initialize it")
	}
	identity := strings.TrimSpace(string(raw))
	decoded, err := hex.DecodeString(identity)
	if len(identity) != 32 || err != nil || len(decoded) != 16 {
		return "", errors.New("board host identity is corrupt; recovery required")
	}
	return identity, nil
}

func publicBoardReadError(prefix string, err error) string {
	if err != nil && strings.Contains(err.Error(), "evidence recovery required") {
		return PublicCommandDetail(prefix+": evidence recovery required", err)
	}
	return PublicCommandDetail(prefix, err)
}

func verifyBaseRootIdentity(baseRoot, expected string) (string, error) {
	identity, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		return "", errors.New(PublicCommandDetail("board root identity", err))
	}
	if expected != "" && identity != expected {
		return "", errors.New("board root identity mismatch: root directory changed since open")
	}
	return identity, nil
}

func openVerifiedBoardView(ctx context.Context, baseRoot, expectedIdentity string) (Snapshot, Config, Freshness, error) {
	identity, err := verifyBaseRootIdentity(baseRoot, expectedIdentity)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, err
	}
	home, err := amqhome.Dir()
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, errors.New(PublicCommandDetail("resolve AMQ home", err))
	}
	host, err := readBoardHostIDFile(filepath.Join(home, "board-host-id"))
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, fmt.Errorf("board host: %w", err)
	}
	store, err := NewStore(baseRoot, identity, host)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, errors.New(PublicCommandDetail("open board store", err))
	}
	cfg, warnings := LoadConfig(filepath.Join(home, ConfigFile), "")
	if len(warnings) > 0 {
		return Snapshot{}, Config{}, Freshness{}, errors.New("board config has invalid settings")
	}
	s, err := store.ReadView(ctx)
	if err != nil {
		return Snapshot{}, Config{}, Freshness{}, errors.New(publicBoardReadError("read board publication", err) + "; refresh the board and retry")
	}
	if _, err := verifyBaseRootIdentity(baseRoot, identity); err != nil {
		return Snapshot{}, Config{}, Freshness{}, err
	}
	freshness := store.Freshness()
	if err := CheckFreshnessAt(s, cfg.Board, time.Now(), freshness); err != nil {
		return Snapshot{}, Config{}, Freshness{}, err
	}
	return s, cfg.Board, freshness, nil
}

// QueryReviewModels reads the published board view for baseRoot and evaluates
// source coverage plus ModelAt for each requested seat event.
func QueryReviewModels(ctx context.Context, baseRoot, expectedIdentity string, events []boardcontract.ReviewModelEvent) (boardcontract.ReviewModelsResponse, error) {
	s, _, _, err := openVerifiedBoardView(ctx, baseRoot, expectedIdentity)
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
	s, cfg, freshness, err := openVerifiedBoardView(ctx, baseRoot, expectedIdentity)
	if err != nil {
		return boardcontract.ReviewerCapacityResponse{}, err
	}
	now := time.Now().UTC()
	model := s.ProjectCheck(cfg, now, freshness)
	if err := s.EvidenceError(); err != nil {
		return boardcontract.ReviewerCapacityResponse{}, errors.New(publicBoardReadError("read board projection", err))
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
		return boardcontract.StaleSettledResponse{}, errors.New(PublicCommandDetail("resolve AMQ home", err))
	}
	hostID, err := readBoardHostIDFile(filepath.Join(home, "board-host-id"))
	if err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	store, err := NewStore(baseRoot, identity, hostID)
	if err != nil {
		return boardcontract.StaleSettledResponse{}, errors.New(PublicCommandDetail("open board store", err))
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
		return boardcontract.StaleSettledResponse{}, errors.New(publicBoardReadError("read the board request projection ("+read+")", err) + "; run amq-board sync to refresh it")
	}
	if _, err := verifyBaseRootIdentity(baseRoot, identity); err != nil {
		return boardcontract.StaleSettledResponse{}, err
	}
	now := time.Now().UTC()
	boardCfg := DefaultConfig()
	if loaded, warnings := LoadConfig(filepath.Join(home, ConfigFile), ""); len(warnings) == 0 {
		boardCfg = loaded.Board
	} else if !dryRun {
		return boardcontract.StaleSettledResponse{}, errors.New("board configuration cannot authorize settlement: config has invalid settings")
	}
	if !dryRun {
		if err := CheckFreshnessAt(snapshot, boardCfg, now, store.Freshness()); err != nil {
			return boardcontract.StaleSettledResponse{}, fmt.Errorf("refuse stale-resolved settlement: %w", err)
		}
		if err := snapshot.EvidenceError(); err != nil {
			return boardcontract.StaleSettledResponse{}, errors.New(publicBoardReadError("refuse stale-resolved settlement", err) + "; run amq-board sync")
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
