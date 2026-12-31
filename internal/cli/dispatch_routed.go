package cli

import (
	"fmt"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// repairDispatchClocks rearms only absent timers on an idempotent remote
// assignment retry. Existing timers keep their original identity and due time.
func repairDispatchClocks(auth outgoingMessage, follow, news time.Duration, opener thread.Entry) error {
	if len(opener.To) != 1 {
		return fmt.Errorf("remote assignment %s has no single clock recipient", opener.ID)
	}
	auth.recipients = []string{opener.To[0]}
	if follow <= 0 && news <= 0 {
		completion, err := followup.ReadCompletion(auth.sourceFS, auth.me, opener.ID)
		if err != nil {
			return fmt.Errorf("read completion clock for %s: %w", opener.ID, err)
		}
		newsTimer, err := followup.ReadNews(auth.sourceFS, auth.me, opener.ID)
		if err != nil {
			return fmt.Errorf("read news clock for %s: %w", opener.ID, err)
		}
		if completion.RequestID != "" || newsTimer.RequestID != "" {
			return nil
		}
		return UsageError("remote assignment requires --follow-up or --news-within")
	}
	auth.thread = opener.Thread
	auth.subject = opener.Subject
	auth.kind = opener.Kind
	auth.followUp = follow
	auth.newsWithin = news
	if follow > 0 {
		timer, err := followup.ReadCompletion(auth.sourceFS, auth.me, opener.ID)
		if err != nil {
			return fmt.Errorf("read completion clock for %s: %w", opener.ID, err)
		}
		if timer.RequestID == "" {
			if _, err := armFollowUp(auth, opener.ID, opener.RawTime); err != nil {
				return err
			}
		}
	}
	if news > 0 {
		timer, err := followup.ReadNews(auth.sourceFS, auth.me, opener.ID)
		if err != nil {
			return fmt.Errorf("read news clock for %s: %w", opener.ID, err)
		}
		if timer.RequestID == "" {
			if _, err := armNews(auth, opener.ID, opener.RawTime); err != nil {
				return err
			}
		}
	}
	return nil
}

func writeRemoteDispatchInspection(root, actor, opener string) error {
	trace := fmt.Sprintf("amq trace %s --from %s --follow --json --root %s", shellQuote(opener), shellQuote(actor), shellQuote(root))
	status := fmt.Sprintf("amq-bridge status --root %s", shellQuote(root))
	return writeStderr("%s\n%s\n", trace, status)
}
