// Package collect is the bounded usage collection procedure. Read returns
// the sanitized fact snapshot and starts nothing. Run is one bounded pass:
// it decides from the journal whether a dispatch is due, takes the one
// collector lock without waiting, reserves the dispatch durably, starts the
// provider's child process, publishes the facts and records completion. No
// work survives the call.
package collect

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usageformat/codexrpc"
	"github.com/avivsinai/agent-message-queue/internal/usagehold"
	claudenorm "github.com/avivsinai/agent-message-queue/internal/usagenormalize/claude"
	codexnorm "github.com/avivsinai/agent-message-queue/internal/usagenormalize/codex"
	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

// Request describes which installed harnesses one bounded pass may query.
// All reads use an explicit harness home, never a credential file.
type Request struct {
	Claude Claude
	// Interval and Deadline bound one whole pass.
	Interval time.Duration
	Deadline time.Duration
	// ClientName and ClientVersion identify the caller to the app-server.
	ClientName, ClientVersion string
	// History optionally adds local Claude/pi transcript collection to the pass.
	History History
	// Codex optionally adds account identity and plan collection to the pass.
	Codex Codex
}

// Codex names the Codex CLI and the Codex homes to read limits for. An
// empty Bin collects nothing.
type Codex struct {
	Bin   string
	Homes []string
}

// Claude names the Claude Code CLI and its homes for auth classification.
type Claude struct {
	Bin   string
	Homes []string
}

// operation names the Codex dispatch in the journal.
const (
	operation = "codex.app-server.rate-limits"
	claudeOp  = "claude.auth-status"
)

// versionDeadline bounds `codex --version`, which makes no network call,
// inside the pass deadline.
const versionDeadline = 2 * time.Second

// Output bounds for the two child processes.
const (
	maxVersionOut = 4 << 10
	maxRPCOut     = 1 << 20
)

// Read returns the fact snapshot. An unreadable snapshot is a failure fact,
// not an error.
func Read(_ context.Context, read edge.SnapshotReader) usage.Result {
	r, err := read.LoadFacts()
	if err != nil {
		return infraFailure(usage.FailCacheRead, err)
	}
	return r
}

// Due reports whether any configured home has neither a fresh reading nor a
// fresh identity. It reads facts only; Run still applies the journal's holds.
func Due(facts usage.Result, req Request, now time.Time) bool {
	for _, provider := range []struct {
		bin, name string
		homes     []string
	}{
		{req.Claude.Bin, usage.ProviderClaude, req.Claude.Homes},
		{req.Codex.Bin, usage.ProviderCodex, req.Codex.Homes},
	} {
		if dueProvider(facts, provider.name, provider.bin, provider.homes, now, req.Interval) {
			return true
		}
	}
	return false
}

func eligibleHomes(provider, bin string, homes []string) []string {
	if bin == "" {
		return nil
	}
	out := make([]string, 0, len(homes))
	for _, home := range homes {
		if provider == usage.ProviderClaude {
			projects, err := os.Stat(filepath.Join(home, "projects"))
			if err != nil || !projects.IsDir() {
				continue
			}
		}
		out = append(out, home)
	}
	return out
}

func dueProvider(facts usage.Result, provider, bin string, homes []string, now time.Time, interval time.Duration) bool {
	homes = eligibleHomes(provider, bin, homes)
	for _, h := range homes {
		f := facts.ForHome(provider, h)
		a := usage.Assess(facts, provider, h, now, interval)
		freshIdentity := false
		for _, id := range f.Identities {
			t := id.Evidence.ObservedAt
			if !t.After(now) && now.Sub(t) <= interval {
				freshIdentity = true
			}
		}
		if provider == usage.ProviderCodex && a.Status != usage.StatusFresh {
			return true
		}
		if provider == usage.ProviderClaude && a.Status != usage.StatusFresh && !freshIdentity {
			return true
		}
	}
	return false
}

// Run is one bounded collection pass. It returns the current facts, the
// newly collected ones included, with any failure of this pass as a failure
// fact; a pass that finds nothing due, or the collector lock held, returns
// the snapshot unchanged. A pass keeps no state for the next: all pacing
// lives in the durable journal.
func Run(ctx context.Context, req Request, fx edge.Effects) usage.Result {
	if req.historyEnabled() && req.Interval > 0 && req.Deadline > 0 {
		facts := runFacts(ctx, req, fx)
		historyResult, _ := runHistoryIfDue(ctx, req, fx)
		logHistoryFailures(historyResult)
		return facts
	}
	return runFacts(ctx, req, fx)
}

func runFacts(ctx context.Context, req Request, fx edge.Effects) usage.Result {
	facts, err := fx.Store.LoadFacts()
	if err != nil {
		// An unreadable snapshot is replaced by the next publication.
		facts = infraFailure(usage.FailCacheRead, err)
	}
	if (req.Codex.Bin == "" || len(req.Codex.Homes) == 0) && (req.Claude.Bin == "" || len(req.Claude.Homes) == 0) && !req.historyEnabled() {
		return facts
	}
	if req.Interval <= 0 || req.Deadline <= 0 {
		return usage.Merge(facts, infraFailure(usage.FailReservation, errors.New("interval and deadline must be positive")))
	}
	// One deadline bounds the whole pass: any version check, reservation
	// and provider query with its exit. The reservation records what is
	// left of it, counted from its own clock reading.
	ctx, cancel := context.WithTimeout(ctx, req.Deadline)
	defer cancel()
	journal, err := fx.Store.LoadJournal()
	if err != nil && !errors.Is(err, edge.ErrCorrupt) {
		return usage.Merge(facts, infraFailure(usage.FailJournal, err))
	}
	// A corrupt journal is set aside below, under the lock; until then it
	// counts as empty.
	if err != nil {
		journal = edge.Journal{}
	}
	if noDue(req, journal.Attempts, fx.Clock()) {
		return facts
	}
	release, ok, err := fx.Store.TryLock()
	if err != nil {
		return usage.Merge(facts, infraFailure(usage.FailLock, err))
	}
	if !ok {
		return facts
	}
	defer release()

	// Another holder may have collected between the first look and the
	// lock: decide again from what is on disk now.
	var problems usage.Result
	if facts, err = fx.Store.LoadFacts(); err != nil {
		facts, problems = usage.Result{}, infraFailure(usage.FailCacheRead, err)
	}
	if journal, err = fx.Store.LoadJournal(); err != nil {
		if !errors.Is(err, edge.ErrCorrupt) {
			return usage.Merge(facts, usage.Merge(problems, infraFailure(usage.FailJournal, err)))
		}
		kept, aside := fx.Store.SetAsideJournal()
		if aside != nil && kept == "" {
			return usage.Merge(facts, usage.Merge(problems, infraFailure(usage.FailJournal, errors.Join(err, aside))))
		}
		journal = edge.Journal{}
		problems = usage.Merge(problems, infraFailure(usage.FailJournalRecovered, errors.Join(errors.New(err.Error()+"; kept as "+kept), aside)))
	}
	problems = usage.Merge(problems, droppedAttempts(journal))
	now := fx.Clock()
	provider, home, ok := nextHome(req, journal.Attempts, now)
	if !ok {
		return usage.Merge(facts, problems)
	}
	if provider == usage.ProviderClaude {
		return usage.Merge(collectClaude(ctx, req, home, facts, journal, now, deadline(now, ctx), fx), problems)
	}
	// The deadline is measured on the monotonic clock and added to the one
	// reading that is also the reservation time, so a wall clock step cannot
	// put the deadline before the reservation.
	notAfter := now
	if d, ok := ctx.Deadline(); ok {
		notAfter = now.Add(max(time.Until(d), 0))
	}
	return usage.Merge(collectCodex(ctx, req, home, facts, journal, now, notAfter, fx), problems)
}

func deadline(now time.Time, ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return now.Add(max(time.Until(d), 0))
	}
	return now
}

func noDue(req Request, attempts []usage.Attempt, now time.Time) bool {
	_, _, ok := nextHome(req, attempts, now)
	return !ok
}

func nextHome(req Request, attempts []usage.Attempt, now time.Time) (provider, home string, ok bool) {
	codexHomes := eligibleHomes(usage.ProviderCodex, req.Codex.Bin, req.Codex.Homes)
	claudeHomes := eligibleHomes(usage.ProviderClaude, req.Claude.Bin, req.Claude.Homes)
	codexHome, codexOK := usagehold.Next(usage.ProviderCodex, codexHomes, attempts, now, usagehold.DefaultRules)
	claudeHome, claudeOK := usagehold.Next(usage.ProviderClaude, claudeHomes, attempts, now, usagehold.DefaultRules)
	switch {
	case !codexOK && !claudeOK:
		return "", "", false
	case !codexOK:
		return usage.ProviderClaude, claudeHome, true
	case !claudeOK:
		return usage.ProviderCodex, codexHome, true
	case latestAttempt(usage.ProviderClaude, claudeHome, attempts).Before(latestAttempt(usage.ProviderCodex, codexHome, attempts)):
		return usage.ProviderClaude, claudeHome, true
	default:
		return usage.ProviderCodex, codexHome, true
	}
}

func latestAttempt(provider, home string, attempts []usage.Attempt) (latest time.Time) {
	for _, a := range attempts {
		if a.Key.Provider == provider && a.Key.Home == home && a.ReservedAt.After(latest) {
			latest = a.ReservedAt
		}
	}
	return latest
}

// collectCodex reads one home's limits under the collector lock. ctx and
// notAfter carry the pass deadline.
func collectCodex(ctx context.Context, req Request, home string, facts usage.Result, journal edge.Journal, now, notAfter time.Time, fx edge.Effects) usage.Result {
	attempt := usage.Attempt{
		ID:         usage.ProviderCodex + ":" + home + ":" + strconv.FormatInt(now.UnixNano(), 10),
		Operation:  operation,
		Key:        usage.Account{Provider: usage.ProviderCodex, Home: home},
		ReservedAt: now,
		DeadlineAt: notAfter,
		Interval:   req.Interval,
	}
	ev := usage.Evidence{Source: codexnorm.Source, Contract: codexrpc.Contract, ObservedAt: now}

	// The version check makes no network call, so it runs before the
	// reservation; output that names no version is held like any failure.
	vctx, vcancel := context.WithTimeout(ctx, versionDeadline)
	vr := fx.Command(vctx, edge.Command{Path: req.Codex.Bin, Args: codexrpc.VersionArgs, MaxOut: maxVersionOut})
	vcancel()
	var got usage.Result
	version, versionOK := codexrpc.Version(vr.Stdout)
	switch {
	case vr.Failure != "":
		got = homeFailure(attempt.Key, ev, vr.Failure, "codex --version: "+errText(vr.Err))
	case !versionOK:
		got = homeFailure(attempt.Key, ev, usage.FailUnsupportedVersion, "codex --version printed no version")
	}
	if len(got.Failures) > 0 {
		return finish(facts, got, attempt, fx.Clock(), journal, fx)
	}
	ev.ProducerVersion = usage.Some(version)

	// Codex canonicalizes CODEX_HOME and names the result in its initialize
	// reply, so the run is given the canonical path and checked against it.
	// A home that does not resolve has no login to read.
	codexHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		got = homeFailure(attempt.Key, ev, usage.FailNotLoggedIn, "Codex home: "+errText(err))
		return finish(facts, got, attempt, fx.Clock(), journal, fx)
	}

	journal.Attempts = usagehold.Prune(append(journal.Attempts, attempt), now)
	if err := fx.Store.SaveJournal(journal); err != nil {
		return usage.Merge(facts, homeFailure(attempt.Key, ev, usage.FailReservation, errText(err)))
	}

	// The reservation holds others back only until its deadline: past it,
	// starting the child could overlap a dispatch another process now
	// believes is allowed.
	start := fx.Clock()
	if !start.Before(attempt.DeadlineAt) {
		ev.ObservedAt = start
		got = homeFailure(attempt.Key, ev, usage.FailTimeout, "pass deadline passed before the app-server started")
		return finish(facts, got, attempt, start, journal, fx)
	}
	cctx, cancel := context.WithTimeout(ctx, attempt.DeadlineAt.Sub(start))
	attempt.StartedAt = usage.Some(start)
	reply := fx.Command(cctx, edge.Command{
		Path:   req.Codex.Bin,
		Args:   codexrpc.Args,
		Env:    []string{"CODEX_HOME=" + codexHome},
		Stdin:  codexrpc.Requests(req.ClientName, req.ClientVersion),
		MaxOut: maxRPCOut,
		Done:   codexrpc.Done,
	})
	cancel()
	done := fx.Clock()
	attempt.ExitCode = reply.ExitCode
	ev.ObservedAt = done
	got = codexnorm.Normalize(codexrpc.Parse(reply.Stdout), home, codexHome, ev)
	if reply.Failure != "" {
		got = usage.Merge(homeFailure(attempt.Key, ev, reply.Failure, "codex app-server: "+errText(reply.Err)), got)
	}
	return finish(facts, got, attempt, done, journal, fx)
}

// collectClaude authenticates one home under the collector lock. Never run
// it for a home without Claude's projects directory: auth status may
// initialize an otherwise empty home. A skipped home remains unknown.
func collectClaude(ctx context.Context, req Request, home string, facts usage.Result, journal edge.Journal, now, notAfter time.Time, fx edge.Effects) usage.Result {
	projects, err := os.Stat(filepath.Join(home, "projects"))
	if err != nil || !projects.IsDir() {
		return facts
	}
	attempt := usage.Attempt{
		ID:        usage.ProviderClaude + ":" + home + ":" + strconv.FormatInt(now.UnixNano(), 10),
		Operation: claudeOp, Key: usage.Account{Provider: usage.ProviderClaude, Home: home},
		ReservedAt: now, DeadlineAt: notAfter, Interval: req.Interval,
	}
	ev := usage.Evidence{Source: claudenorm.Source, Contract: claudenorm.Contract, ObservedAt: now}
	journal.Attempts = usagehold.Prune(append(journal.Attempts, attempt), now)
	if err := fx.Store.SaveJournal(journal); err != nil {
		return usage.Merge(facts, homeFailure(attempt.Key, ev, usage.FailReservation, errText(err)))
	}
	start := fx.Clock()
	if !start.Before(notAfter) {
		ev.ObservedAt = start
		return finish(facts, homeFailure(attempt.Key, ev, usage.FailTimeout, "pass deadline passed before auth status started"), attempt, start, journal, fx)
	}
	attempt.StartedAt = usage.Some(start)
	cctx, cancel := context.WithTimeout(ctx, notAfter.Sub(start))
	reply := fx.Command(cctx, edge.Command{Path: req.Claude.Bin, Args: claudenorm.Args,
		Env: []string{"CLAUDE_CONFIG_DIR=" + home}, MaxOut: claudenorm.MaxOutput})
	cancel()
	done := fx.Clock()
	attempt.ExitCode, ev.ObservedAt = reply.ExitCode, done
	var got usage.Result
	switch {
	case reply.Failure != "":
		got = homeFailure(attempt.Key, ev, reply.Failure, "claude auth status: "+errText(reply.Err))
	case reply.ExitCode.Presence != usage.Present:
		got = homeFailure(attempt.Key, ev, usage.FailMalformed, "auth status exit unavailable")
	case reply.ExitCode.Value != 0:
		got = homeFailure(attempt.Key, ev, usage.FailNotLoggedIn, "claude auth status exited nonzero")
	default:
		got = claudenorm.Normalize(reply.Stdout, home, ev)
	}
	return finish(facts, got, attempt, done, journal, fx)
}

// finish publishes one home's new facts and records the attempt complete.
// New windows or money replace Codex's previous readings; an identity-only
// pass preserves them. Claude preserves distinct identity history and never
// erases or re-attributes independently sourced quota in an auth-only pass.
// A snapshot that was not written records the attempt as failed.
func finish(facts, got usage.Result, attempt usage.Attempt, done time.Time, journal edge.Journal, fx edge.Effects) usage.Result {
	home := attempt.Key.Home
	provider := attempt.Key.Provider
	prev := facts.ForHome(provider, home)
	identityOnly := provider == usage.ProviderCodex && len(got.Windows) == 0 && len(got.Money) == 0
	if len(got.Identities) > 0 {
		prior := prev.Identities
		prev.Identities = nil
		for _, old := range prior {
			replaced := false
			for _, fresh := range got.Identities {
				if old.Account.Remote == fresh.Account.Remote && old.Account.Org == fresh.Account.Org {
					replaced = true
				}
			}
			if !replaced {
				prev.Identities = append(prev.Identities, old)
			}
		}
	}
	prev.Failures = nil
	// Identity-only auth never re-attributes quota or another login.
	// A full Codex read replaces only observations of accounts present
	// in its reply, preserving other logins in this home.
	if provider == usage.ProviderCodex && !identityOnly {
		prev.Windows = retainOtherAccounts(prev.Windows, got)
		prev.Money = retainOtherAccounts(prev.Money, got)
		prev.Buckets = retainOtherAccounts(prev.Buckets, got)
	}
	next := usage.Merge(prev, got)
	facts = usage.Merge(facts.WithoutHome(provider, home), next)

	var problems usage.Result
	if err := fx.Store.SaveFacts(facts); err != nil {
		problems = homeFailure(attempt.Key, usage.Evidence{ObservedAt: done}, usage.FailCacheWrite, errText(err))
	}
	attempt.FinishedAt = usage.Some(done)
	switch {
	case len(got.Failures) > 0 && len(got.Windows) == 0 && len(got.Money) == 0 && len(got.Identities) == 0:
		// A pass that produced identity only is also a successful read: its
		// failure stays a fact beside any retained window and money readings.

		// A pass that read limits backs off nothing: its failure stays a
		// fact, and the readings keep their interval.
		attempt.FailureCode = got.Failures[0].Value.Code
	case len(problems.Failures) > 0:
		attempt.FailureCode = usage.FailCacheWrite
	}
	replaced := false
	for i := range journal.Attempts {
		if journal.Attempts[i].ID == attempt.ID {
			journal.Attempts[i], replaced = attempt, true
		}
	}
	if !replaced {
		journal.Attempts = append(journal.Attempts, attempt)
	}
	journal.Attempts = usagehold.Prune(journal.Attempts, done)
	if err := fx.Store.SaveJournal(journal); err != nil {
		problems = usage.Merge(problems, homeFailure(attempt.Key, usage.Evidence{ObservedAt: done}, usage.FailCacheWrite, "journal: "+errText(err)))
	}
	return usage.Merge(facts, problems)
}

// droppedAttempts is the diagnostic for journal attempts the reader rejected;
// the pass goes on without them and its next save removes them.
func droppedAttempts(j edge.Journal) usage.Result {
	var out usage.Result
	for _, d := range j.Dropped {
		out = usage.Merge(out, infraFailure(usage.FailJournalRecovered, errors.New("dropped "+d)))
	}
	return out
}

// retainOtherAccounts drops only readings of accounts explicitly present
// in the new home read; an account switch must not delete another login's
// durable quota, money or bucket observations.
func retainOtherAccounts[T any](prior []usage.Fact[T], got usage.Result) []usage.Fact[T] {
	replaced := map[string]bool{}
	for _, w := range got.Windows {
		replaced[w.Account.Provider+"\x00"+w.Account.Remote] = true
	}
	for _, m := range got.Money {
		replaced[m.Account.Provider+"\x00"+m.Account.Remote] = true
	}
	for _, b := range got.Buckets {
		replaced[b.Account.Provider+"\x00"+b.Account.Remote] = true
	}
	out := make([]usage.Fact[T], 0, len(prior))
	for _, f := range prior {
		if !replaced[f.Account.Provider+"\x00"+f.Account.Remote] {
			out = append(out, f)
		}
	}
	return out
}

func homeFailure(acct usage.Account, ev usage.Evidence, code, detail string) usage.Result {
	return usage.Result{Failures: []usage.Fact[usage.Failure]{{Account: acct, Value: usage.Failure{Code: code, Detail: detail}, Evidence: ev}}}
}

// infraFailure is a failure of the collection itself, not of one home: its
// account names no provider.
func infraFailure(code string, err error) usage.Result {
	return usage.Result{Failures: []usage.Fact[usage.Failure]{{Value: usage.Failure{Code: code, Detail: errText(err)}}}}
}

func errText(err error) string {
	if err == nil {
		return "failed"
	}
	return err.Error()
}
