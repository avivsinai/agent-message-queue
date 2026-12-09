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
	if err := guardReservedOwnerHandle(me); err != nil {
		return err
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	snapshot, err := store.ReadView(ctx)
	if err != nil {
		return fmt.Errorf("read the board request projection: %w; run amq-board sync to refresh it", err)
	}
	now := time.Now().UTC()
	selected := board.SettledRequests(snapshot.RequestView(now), me, pin.Session, owedBy)
	result := staleSettleResult{Schema: staleSettledSchema, GeneratedAt: now.Format(time.RFC3339), DryRun: dryRun, Settled: []staleSettleEntry{}}
	var firstErr error
	for _, candidate := range selected {
		entry := staleSettleEntry{Thread: candidate.Request.Message.Thread, OwedBy: candidate.Request.SettleBy[0], Reason: candidate.Reason, SettleCommand: candidate.Request.SettleCommand, Status: "would settle"}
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
			entry.Error = "resolved request has no exact settlement command"
			line = fmt.Sprintf("unreadable: %s in %s has no exact settlement command", entry.Thread, entry.OwedBy.Handle)
			if firstErr == nil {
				firstErr = errors.New(entry.Error)
			}
		}
		if !candidate.NotYours && candidate.Settlement != nil && !dryRun {
			entry.Status = "settled"
			entry.MessageID, err = deliverStaleSettlement(common, candidate.Settlement)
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
// recipient or relaxes the source session pin.
func deliverStaleSettlement(common *commonFlags, settlement *board.Settlement) (id string, err error) {
	err = runReplyStep([]string{
		"--root", settlement.Root,
		"--ignore-session-pin",
		"--me", settlement.OwedBy,
		"--id", settlement.RequestID,
		"--kind", "status",
		"--labels", "done",
		"--notify", "passive",
	}, func(message outgoingMessage) error {
		message.body = board.SettledReplyBody()
		message.strict = common.Strict
		message.silent = true
		message.outID = &id
		return deliverOutgoing(message)
	})
	return id, err
}
