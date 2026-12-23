package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	dailyDigestBodyLimit  = 3400
	dailyDigestGroupLimit = 5
)

// dailyDigestGroups is the complete allowlist for the owner digest. Other
// floor problems remain the lead's ordinary floor work.
var dailyDigestGroups = []struct {
	name  string
	kinds []board.ProblemKind
}{
	{name: "PROMISE OVERDUE", kinds: []board.ProblemKind{board.ProblemPromiseOverdue}},
	{name: "OVERDUE", kinds: []board.ProblemKind{board.ProblemReplyOverdue, board.ProblemNewsOverdue, board.ProblemInstructionOverdue}},
	{name: "WAITING ON OWNER", kinds: []board.ProblemKind{board.ProblemDecisionWithoutOptions, board.ProblemDoorWithoutGo, board.ProblemSeatWaitsOnDialog}},
	{name: "ORPHANED", kinds: []board.ProblemKind{board.ProblemNotWorked, board.ProblemSeatSilentOnWork}},
}

func dailyDigestGroup(problem board.Problem) string {
	for _, group := range dailyDigestGroups {
		if slices.Contains(group.kinds, problem.Kind) {
			return group.name
		}
	}
	return ""
}

func formatDailyDigest(day string, problems []board.Problem) string {
	lines := []string{"Daily owner digest " + day}
	for _, group := range dailyDigestGroups {
		var rows []string
		for _, problem := range problems {
			if dailyDigestGroup(problem) != group.name {
				continue
			}
			text := strings.Join(strings.Fields(problem.Text), " ")
			if text != "" {
				rows = append(rows, text)
			}
		}
		if len(rows) == 0 {
			continue
		}
		lines = append(lines, "", group.name)
		shown := min(len(rows), dailyDigestGroupLimit)
		for _, row := range rows[:shown] {
			lines = append(lines, "- "+row)
		}
		if len(rows) > shown {
			lines = append(lines, fmt.Sprintf("+%d more", len(rows)-shown))
		}
	}
	const omitted = "\n+More rows omitted."
	var body strings.Builder
	for _, line := range lines {
		if body.Len()+len(line)+1 > dailyDigestBodyLimit-len(omitted) {
			body.WriteString(omitted)
			break
		}
		body.WriteString(line)
		body.WriteByte('\n')
	}
	return body.String()
}

func dailyDigestDue(configured string, now time.Time) (string, bool) {
	if configured == "" {
		return "", false
	}
	wall, err := time.ParseInLocation("15:04", configured, now.Location())
	if err != nil {
		return "", false
	}
	year, month, day := now.Date()
	scheduled := time.Date(year, month, day, wall.Hour(), wall.Minute(), 0, 0, now.Location())
	return now.Format("2006-01-02"), !now.Before(scheduled)
}

func dailyDigestAlreadySent(root, observer string, recipients []string, day string, location *time.Location, matchRecipients bool) (bool, error) {
	entries, err := os.ReadDir(fsq.AgentOutboxSent(root, observer))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	wantRecipients := slices.Clone(recipients)
	slices.Sort(wantRecipients)
	label := "daily-digest:" + day
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		created, ok := format.IDTime(strings.TrimSuffix(entry.Name(), ".md"))
		if !ok || created.In(location).Format("2006-01-02") != day {
			continue
		}
		raw, err := fsq.ReadRegularNoFollowBounded(filepath.Join(fsq.AgentOutboxSent(root, observer), entry.Name()), 256<<10)
		if err != nil {
			return false, err
		}
		message, err := format.ParseMessage(raw)
		if err != nil {
			return false, err
		}
		gotRecipients := slices.Clone(message.Header.To)
		slices.Sort(gotRecipients)
		if slices.Contains(message.Header.Labels, label) && (!matchRecipients || slices.Equal(gotRecipients, wantRecipients)) {
			return true, nil
		}
	}
	return false, nil
}

type dailyDigestRoute struct {
	Recipients []string `json:"recipients,omitempty"`
	Session    string   `json:"session,omitempty"`
	Source     string   `json:"source,omitempty"`
	Error      string   `json:"error,omitempty"`
}

func resolveDailyDigestRoute(state board.Snapshot, cfg board.Config, now time.Time, fresh board.Freshness, explicit []string, observer, observerSession string) (dailyDigestRoute, error) {
	if len(explicit) > 0 {
		return dailyDigestRoute{Recipients: slices.Clone(explicit), Source: "flag"}, nil
	}
	if observerSession == "" {
		return dailyDigestRoute{}, errors.New("daily digest inferred routing needs a named observer session: run with --session <name> where the observer is registered, or pass --notify <handle> registered in the base session")
	}
	coordinator, count, err := board.PublishedCoordinator(state, cfg, now, version, fresh)
	if err == nil {
		err = state.EvidenceError()
	}
	if err == nil && count != 1 {
		err = errors.New("no unique published coordinator")
	}
	if err != nil {
		return dailyDigestRoute{}, fmt.Errorf("published coordinator route is unavailable: %w; keep the board fresh, or pass --notify <handle>", err)
	}
	if coordinator.Handle == observer && coordinator.Session == observerSession {
		return dailyDigestRoute{}, fmt.Errorf("daily digest observer %q cannot also be the published coordinator in %s; choose a different observer or coordinator", observer, board.SessionDescription(coordinator.Session))
	}
	return dailyDigestRoute{Recipients: []string{coordinator.Handle}, Session: coordinator.Session, Source: "published_role"}, nil
}

type dailyDigestNotifier struct {
	store      board.Store
	env        board.Env
	session    string
	observer   string
	recipients []string
	log        io.Writer
	sentDay    string
	doneDay    string
	logDay     string
	logged     map[string]bool
}

func (n *dailyDigestNotifier) decision(day, text string) {
	if n.log == nil {
		return
	}
	if n.logDay != day {
		n.logDay, n.logged = day, map[string]bool{}
	}
	if n.logged[text] {
		return
	}
	n.logged[text] = true
	_, _ = fmt.Fprintf(n.log, "amq-board: daily digest %s: %s\n", day, text)
}

func (n *dailyDigestNotifier) needsEvaluation(cfg board.Config) bool {
	now := time.Now()
	if n.env.Now != nil {
		now = n.env.Now()
	}
	day, due := dailyDigestDue(cfg.DailyDigest, now)
	return due && n.sentDay != day && n.doneDay != day
}

func (n *dailyDigestNotifier) after(ctx context.Context, cfg board.Config, report board.NotifyReport) {
	now := time.Now()
	if n.env.Now != nil {
		now = n.env.Now()
	}
	day, due := dailyDigestDue(cfg.DailyDigest, now)
	if !due {
		return
	}
	if n.sentDay == day {
		n.decision(day, "skipped-already-sent")
		return
	}
	if n.doneDay == day {
		n.decision(day, "skipped-healthy")
		return
	}
	if !report.Evaluated || report.Err != nil {
		reason := "floor was not evaluated"
		if report.Err != nil {
			reason = report.Err.Error()
		}
		n.decision(day, "failed: "+reason)
		return
	}
	problems := board.ActiveProblems(report.Model, report.Problems, now)
	if !slices.ContainsFunc(problems, func(problem board.Problem) bool {
		return dailyDigestGroup(problem) != "" && len(strings.Fields(problem.Text)) > 0
	}) {
		n.doneDay = day
		n.decision(day, "skipped-healthy")
		return
	}
	route, err := resolveDailyDigestRoute(report.State.ViewContext(ctx), cfg, now, n.store.Freshness(), n.recipients, n.observer, n.session)
	if err != nil {
		n.decision(day, "failed: "+err.Error())
		return
	}
	root := n.store.BaseRoot
	if n.session != "" {
		root = filepath.Join(root, n.session)
	}
	err = lock.WithExclusiveFileLockUntil(filepath.Join(n.store.Dir, "notify.lock"), func() bool { return ctx.Err() != nil }, func() error {
		already, err := dailyDigestAlreadySent(root, n.observer, route.Recipients, day, now.Location(), route.Source != "published_role")
		if err != nil {
			return err
		}
		if already {
			n.sentDay = day
			n.decision(day, "skipped-already-sent")
			return nil
		}
		body := formatDailyDigest(day, problems)
		in, ok := n.env.Run.(board.InputRunner)
		if !ok {
			return errors.New("daily digest runner does not support stdin")
		}
		argv := []string{"amq", "send", "--me", n.observer, "--to", strings.Join(route.Recipients, ","),
			"--kind", "status", "--priority", "normal", "--notify", "wake",
			"--subject", "Daily owner digest " + day, "--labels", "daily-digest:" + day, "--body", "-"}
		if route.Session != "" && route.Session != n.session {
			argv = append(argv, "--session", route.Session)
		}
		if len(route.Recipients) > 1 {
			argv = append(argv, "--thread", "daily-digest/"+day)
		}
		if _, err := in.WithInput(strings.NewReader(body)).Run(ctx, n.env.Dir, argv); err != nil {
			return err
		}
		n.sentDay = day
		n.decision(day, "sent to "+strings.Join(route.Recipients, ",")+" ("+route.Source+")")
		return nil
	})
	if err != nil {
		n.decision(day, "failed: "+err.Error())
	}
}

func validateDailyDigestRecipients(cfg board.Config, recipients []string, observer, observerSession string) error {
	if cfg.DailyDigest == "" || len(recipients) > 0 {
		return nil
	}
	if observer == "" {
		return errors.New("daily_digest requires --as; without --notify it uses the unique published coordinator")
	}
	if observerSession == "" {
		return errors.New("daily digest inferred routing needs a named observer session: run with --session <name> where the observer is registered, or pass --notify <handle> registered in the base session")
	}
	return nil
}
