package cli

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
	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

const staleSettledSchema = "amq/thread-settle-stale-resolved/v1"

type staleSettleEntry struct {
	Thread        string            `json:"thread"`
	OwedBy        board.Participant `json:"owed_by"`
	OpenerID      string            `json:"opener_id"`
	Reason        string            `json:"reason"`
	Status        string            `json:"status"`
	SettleCommand string            `json:"settle_command"`
	MessageID     string            `json:"message_id,omitempty"`
	Error         string            `json:"error,omitempty"`
}

type staleSettleResult struct {
	Schema      string             `json:"schema"`
	GeneratedAt string             `json:"generated_at"`
	DryRun      bool               `json:"dry_run"`
	Settled     []staleSettleEntry `json:"settled"`
}

// runStaleResolvedSettlements wires the fleet projection to reply's existing
// authorization and reducer. Board selection adds no seats or authority.
func runStaleResolvedSettlements(common *commonFlags, rawOwedBy string, dryRun bool) error {
	me, err := normalizeHandle(common.Me)
	if err != nil {
		return UsageError("--me: %v", err)
	}
	if err := requireMe(me); err != nil {
		return err
	}
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(resolveRoot(common.Root), me); err != nil {
			return err
		}
	}
	var owedBy []string
	if rawOwedBy != "" {
		owedBy, err = parseHandles(rawOwedBy)
		if err != nil {
			return UsageError("--owed-by: %v", err)
		}
	}
	root := absPath(resolveRoot(common.Root))
	pin, err := loadSessionPin()
	if err != nil {
		return err
	}

	if err := guardPinnedSourceContext("settle --stale-resolved", root, false, false, common.rootExplicit()); err != nil {
		return err
	}
	if me == reservedHumanHandle {
		if err := guardOwnerProofWrite(root, me); err != nil {
			return err
		}
	}
	session := threadOpenScanRoot(root).Session
	base := baseRootOf(root)
	if pin.Present && isPinnedBaseRootWithPin(root, pin) {
		base = root
	}
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		return err
	}
	home, err := amqhome.Dir()
	if err != nil {
		return err
	}
	hostID, err := readBoardHostID(filepath.Join(home, "board-host-id"))
	if err != nil {
		return err
	}
	store, err := board.NewStore(base, identity, hostID)
	if err != nil {
		return err
	}
	budget := 60 * time.Second
	if dryRun {
		budget = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), budget)
	defer cancel()
	var snapshot board.Snapshot
	read := "verified publication"
	if dryRun {
		read = "request view"
		snapshot, err = store.ReadView(ctx)
	} else {
		snapshot, err = store.ReadPublication(ctx, board.Snapshot{})
	}
	if err != nil {
		return fmt.Errorf("read the board request projection (%s): %w; run amq-board sync to refresh it", read, err)
	}
	now := time.Now().UTC()
	boardCfg := board.DefaultConfig()
	if loaded, warnings := board.LoadConfig(filepath.Join(home, board.ConfigFile), ""); len(warnings) == 0 {
		boardCfg = loaded.Board
	} else if !dryRun {
		return fmt.Errorf("board configuration cannot authorize settlement: %s", strings.Join(warnings, "; "))
	}
	if !dryRun {
		if err := board.CheckFreshnessAt(snapshot, boardCfg, now, store.Freshness()); err != nil {
			return fmt.Errorf("refuse stale-resolved settlement: %w", err)
		}
		if err := snapshot.EvidenceError(); err != nil {
			return fmt.Errorf("refuse stale-resolved settlement from unreadable board evidence: %w; run amq-board sync", err)
		}
	}
	selected := board.SettledRequests(snapshot.RequestViewWithConfig(boardCfg, now), me, session, root, owedBy)
	result := staleSettleResult{Schema: staleSettledSchema, GeneratedAt: now.Format(time.RFC3339), DryRun: dryRun, Settled: []staleSettleEntry{}}
	var firstErr error
	for _, candidate := range selected {
		entry := staleSettleEntry{Thread: candidate.Request.Message.Thread, Reason: candidate.Reason, SettleCommand: candidate.Request.SettleCommand, Status: "would settle"}
		if len(candidate.Request.SettleBy) > 0 {
			entry.OwedBy = candidate.Request.SettleBy[0]
		}
		line := fmt.Sprintf("%s owed by %s: resolved: %s; %s", entry.Thread, entry.OwedBy.Handle, entry.Reason, entry.SettleCommand)
		if candidate.Settlement != nil {
			entry.OpenerID = candidate.Settlement.RequestID
			for _, participant := range candidate.Request.SettleBy {
				if participant.Handle == candidate.Settlement.OwedBy {
					entry.OwedBy = participant
				}
			}
		}
		if candidate.NotYours {
			entry.Status = "not yours"
			line = fmt.Sprintf("not yours: %s (thread %s, resolved: %s)", entry.SettleCommand, entry.Thread, entry.Reason)
		}
		if !candidate.NotYours && candidate.Settlement == nil {
			entry.Status = "unreadable"
			line = fmt.Sprintf("unreadable: %s in %s has no exact settlement command; resolved: %s", entry.Thread, entry.OwedBy.Handle, entry.Reason)
			if !dryRun {
				entry.Error = "resolved request has no exact settlement command"
				if firstErr == nil {
					firstErr = errors.New(entry.Error)
				}
			}
		}
		if !candidate.NotYours && candidate.Settlement != nil && !dryRun {
			entry.Status = "settled"
			caller := *common
			caller.Root = root
			caller.Me = me
			entry.MessageID, err = deliverStaleSettlement(&caller, candidate.Settlement)
			if err != nil {
				entry.Status = "failed"
				entry.Error = err.Error()
				line = fmt.Sprintf("failed: %s (thread %s, owed by %s): %v", entry.SettleCommand, entry.Thread, entry.OwedBy.Handle, err)
				if firstErr == nil {
					firstErr = err
				}
			} else {
				line = fmt.Sprintf("settled %s with %s; thread %s owed by %s; resolved: %s", entry.OpenerID, entry.MessageID, entry.Thread, entry.OwedBy.Handle, entry.Reason)
			}
		}
		result.Settled = append(result.Settled, entry)
		if !common.JSON {
			if err := writeStdout("%s\n", line); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if len(selected) == 0 && !common.JSON {
		if err := writeStdout("No resolved requests to settle.\n"); err != nil {
			return err
		}
	}
	if common.JSON {
		if err := writeJSON(os.Stdout, result); err != nil {
			return errors.Join(firstErr, err)
		}
	}
	return firstErr
}

func readBoardHostID(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("board host identity: %w; run amq-board sync to initialize it", err)
	}
	identity := strings.TrimSpace(string(raw))
	decoded, err := hex.DecodeString(identity)
	if len(identity) != 32 || err != nil || len(decoded) != 16 {
		return "", errors.New("board host identity is corrupt; recovery required")
	}
	return identity, nil
}

// deliverStaleSettlement uses the original message's envelope and the same
// destination authorization as reply. It never synthesizes the destination
// recipient or relaxes the source session pin. The caller's verified root
// is carried in common.Root, so a projection cannot author another root.
func deliverStaleSettlement(common *commonFlags, settlement *board.Settlement) (id string, err error) {
	if settlement == nil {
		return "", UsageError("settlement plan is missing")
	}
	finalRoot := absPath(settlement.Root)
	if !sameTreeIdentity(finalRoot, absPath(common.Root)) {
		return "", ContextMismatchError("settlement root %s differs from caller root %s", finalRoot, common.Root)
	}
	actor := settlement.OwedBy
	if common.Me != "" {
		if norm, normErr := normalizeHandle(common.Me); normErr == nil && norm != settlement.OwedBy && settlement.Requester != "" && norm == settlement.Requester {
			actor = settlement.Requester
		}
	}
	err = runReplyStep([]string{
		"--root", finalRoot,
		"--me", actor,
		"--id", settlement.RequestID,
		"--kind", "status",
		"--labels", "done",
		"--notify", "passive",
	}, func(message outgoingMessage) error {
		message.body = board.SettledReplyBody()
		message.strict = common.Strict
		message.silent = true
		message.outID = &id
		// Each independently reported settlement can have a different reply route.
		return withOutgoingAdmission(message, nil)
	})
	return id, err
}
