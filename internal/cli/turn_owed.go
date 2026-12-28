package cli

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type owedRequest struct {
	ID        string     `json:"id"`
	Subject   string     `json:"subject"`
	Requester string     `json:"requester"`
	AskedAt   time.Time  `json:"asked_at"`
	DueAt     *time.Time `json:"due_at"`
	DueKind   string     `json:"due_kind,omitempty"`
}

// owedReduction reduces the same retained obligation history as thread open,
// for turnOwed and the Stop hook's reminder.
func owedReduction(root *fsq.DeliveryRoot, me, session string, now time.Time) (thread.ScanResult, *thread.Reduction, error) {
	scope := thread.ScanRoot{Root: root.Base(), Session: session}
	cutoff := now.UTC().Add(-thread.DefaultObligationMaxAge)
	cache := loadTurnOwedHeaderCache(root, scope.Root, session, me)
	scan, err := thread.CollectAllCached([]thread.ScanRoot{scope}, cutoff, cache, func(string, error) error { return nil })
	if err != nil {
		return thread.ScanResult{}, nil, err
	}
	red := thread.ReduceObligations([]thread.ScanRoot{scope}, scan.Entries, cutoff, nil)
	cache.Store(scan)
	return scan, red, root.VerifyBase()
}

// owedBy reports whether me still owes ob.
func owedBy(ob *thread.Obligation, me, session string) bool {
	return ob.Open() && ob.Owner == (thread.Participant{Session: session, Handle: me})
}

// turnOwed lists the requests me owes. Deadlines travel with routed messages;
// older local completion timers predate reply_by.
func turnOwed(root *fsq.DeliveryRoot, me, session string, now time.Time) ([]owedRequest, error) {
	_, red, err := owedReduction(root, me, session, now)
	if err != nil {
		return nil, err
	}
	owed := []owedRequest{}
	for _, ob := range red.Obligations {
		if !owedBy(ob, me, session) {
			continue
		}
		opener := ob.Opener
		row := owedRequest{ID: opener.ID, Subject: opener.Subject, Requester: participantLabel(ob.Requester), AskedAt: opener.RawTime.UTC()}
		completion, _ := time.Parse(time.RFC3339Nano, opener.ReplyBy)
		if opener.ReplyBy == "" && ob.Requester.Project == "" && ob.Requester.Session == session && fsq.ValidateHandle(ob.Requester.Handle) == nil {
			timer, err := followup.ReadCompletion(root, ob.Requester.Handle, opener.ID)
			if err != nil {
				return nil, err
			}
			if timer.To == me && timer.TargetProject == "" && (timer.TargetSession == "" || timer.TargetSession == session) {
				completion = timer.Due
			}
		}
		if !completion.IsZero() {
			completion = completion.UTC()
			row.DueAt = &completion
			row.DueKind = "reply"
		}
		news, err := time.Parse(time.RFC3339Nano, opener.NewsBy)
		if !ob.OwnerReplied && err == nil && (completion.IsZero() || !news.After(completion)) {
			news = news.UTC()
			row.DueAt = &news
			row.DueKind = "news"
		}
		owed = append(owed, row)
	}
	slices.SortFunc(owed, func(a, b owedRequest) int {
		switch {
		case a.DueAt == nil && b.DueAt != nil:
			return 1
		case a.DueAt != nil && b.DueAt == nil:
			return -1
		case a.DueAt != nil && !a.DueAt.Equal(*b.DueAt):
			return a.DueAt.Compare(*b.DueAt)
		}
		if c := b.AskedAt.Compare(a.AskedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	if err := root.VerifyBase(); err != nil {
		return nil, err
	}
	return owed[:min(5, len(owed))], nil
}

func owedRequestLines(owed []owedRequest, now time.Time) string {
	var b strings.Builder
	for _, r := range owed {
		subject := strings.TrimSpace(sanitizeForTTY(r.Subject))
		if subject == "" {
			subject = "(no subject)"
		}
		fmt.Fprintf(&b, "owed: %s to %s · asked %s ago · id %s", subject, sanitizeForTTY(r.Requester), formatElapsedSeconds(int64(now.Sub(r.AskedAt)/time.Second)), sanitizeForTTY(r.ID))
		if r.DueAt != nil {
			delta := r.DueAt.Sub(now)
			if delta < 0 {
				fmt.Fprintf(&b, " · %s overdue %s", r.DueKind, formatElapsedSeconds(int64(-delta/time.Second)))
			} else {
				fmt.Fprintf(&b, " · %s due in %s", r.DueKind, formatElapsedSeconds(int64(delta/time.Second)))
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}
