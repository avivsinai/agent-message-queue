package cli

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const sessionRestoreSchema = "amq/session-restore/v1"

var afterSessionRestoreRecordOpen = func() {}

type sessionRestoreResult struct {
	Schema            string `json:"schema"`
	Session           string `json:"session"`
	Outcome           string `json:"outcome"`
	Reason            string `json:"reason,omitempty"`
	DryRun            bool   `json:"dry_run"`
	Path              string `json:"path,omitempty"`
	ArchivePath       string `json:"archive_path,omitempty"`
	OtherArchives     int    `json:"other_archives"`
	TeamRecord        string `json:"team_record"`
	WithdrawnRequests int    `json:"withdrawn_requests"`
	UserUnread        int    `json:"user_unread"`
	DeadLetters       int    `json:"dead_letters"`
	ArmedFollowUps    int    `json:"armed_follow_ups"`
	Project           string `json:"project,omitempty"`
	Next              string `json:"next,omitempty"`
	ExitCode          int    `json:"exit_code"`
	Remedy            string `json:"remedy,omitempty"`
}

func sessionRestoreCommand(base, name string, flags ...string) wakeRemedyArgv {
	return append(newWakeRemedy("amq", "session", "restore", "--root", base, name), flags...)
}

func runSessionRestore(args []string) error {
	fs := flag.NewFlagSet("session restore", flag.ContinueOnError)
	common := addCommonFlags(fs)
	archive := fs.String("archive", "", "UTC timestamp of the archive to restore (default: the newest)")
	dryRun := fs.Bool("dry-run", false, "Inspect without opening the team record or moving the archive")
	usage := usageWithFlags(fs, "amq session restore <name> [--archive UTC-TIMESTAMP] [--dry-run] [--json]",
		"Bring an archived session back: its mail, seats and saved conversations. Open its team record again.",
		"Run from an unpinned owner terminal. No seat is started; the output names the next command. Requests that the removal withdrew stay withdrawn.")
	name, flagArgs, peelErr := peelSessionCreateName(fs, args)
	if peelErr != nil {
		flagArgs = args
	}
	if handled, err := parseFlagsAllowPositionals(fs, flagArgs, usage); handled || err != nil {
		return err
	}
	if peelErr != nil || fs.NArg() != 0 || strings.TrimSpace(name) == "" {
		return UsageError("amq session restore requires exactly one session name; usage: amq session restore feature-x")
	}
	result := sessionRestoreResult{Schema: sessionRestoreSchema, Session: name, Outcome: "action_required", DryRun: *dryRun, TeamRecord: "absent"}
	err := withSessionArchiveBase("restore", common, name, *dryRun, func(baseRoot *fsq.DeliveryRoot, base string) error {
		return runSessionRestoreAtBase(&result, baseRoot, base, name, *archive)
	})
	if err != nil {
		refusal := sessionRefusal(err)
		result.ExitCode, result.Reason, result.Remedy = refusal.code, refusal.reason, refusal.remedy
		return reportSessionRefusal(common.JSON, result, refusal.code, err)
	}
	if common.JSON {
		return writeJSON(os.Stdout, result)
	}
	verb := "Restored"
	if result.DryRun {
		verb = "Would restore"
	}
	next := result.Next
	if result.Project != "" {
		next = "in " + result.Project + ", " + next
	}
	return writeStdout("%s session %q from archive %s (%d other archives); team record %s; %d requests stay withdrawn; user unread %d; dead letters %d; armed follow-ups %d.\nNo seat was started. Next: %s\n",
		verb, name, filepath.Base(result.ArchivePath), result.OtherArchives, result.TeamRecord, result.WithdrawnRequests, result.UserUnread, result.DeadLetters, result.ArmedFollowUps, next)
}

// runSessionRestoreAtBase opens the team record before it moves the folder. A
// stop between the two leaves the state of a stopped removal: an open record,
// no folder, and the archive. Both commands finish from that state.
func runSessionRestoreAtBase(result *sessionRestoreResult, baseRoot *fsq.DeliveryRoot, base, name, archive string) error {
	result.Path = filepath.Join(base, name)
	if _, err := baseRoot.Lstat(name); err == nil {
		return sessionRemoveRefuse(ExitActionRequired, "session_exists", "Session %q already exists at %s. To put an archive in its place, first run %s and then %s", name, result.Path, sessionRemoveCommand(base, name), sessionRestoreCommand(base, name, "--archive", "UTC-TIMESTAMP"))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	named, archives, err := openSessionArchives(baseRoot, base, name)
	if err != nil {
		return err
	}
	defer func() { _ = named.Close() }()
	if archive == "" && len(archives) != 0 {
		archive = archives[len(archives)-1]
	}
	if !slices.Contains(archives, archive) {
		return NotFoundError("session %q has no archive %q; archives: %s", name, archive, strings.Join(archives, ", "))
	}
	archived, err := time.Parse(sessionArchiveTime, archive)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_invalid", "Archive name %s for session %q is not a UTC timestamp. Name another archive with --archive: %s", archive, name, strings.Join(archives, ", "))
	}
	child, err := named.OpenDirectChild(archive)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "archive_invalid", "Open archive %s for session %q: %v", archive, name, err)
	}
	defer func() { _ = child.Close() }()
	result.ArchivePath, result.OtherArchives = child.Base(), len(archives)-1
	if !sameSessionFilesystem(child.Base(), base) {
		return sessionRemoveRefuse(ExitActionRequired, "archive_cross_device", "Archive %s is on another filesystem than the queue %s. A copy loses the identity that the saved conversations need, so nothing is restored. Mount both on one filesystem, then run %s again.", child.Base(), base, sessionRestoreCommand(base, name))
	}
	if err := countSessionRestore(result, child, name); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "retained_state_unverified", "Read archive %s of session %q: %v. Inspect that folder, or name another archive with --archive: %s", archive, name, err, strings.Join(archives, ", "))
	}

	result.Next = newWakeRemedy("amq", "coop", "exec", "--root", result.Path, "--me").String() + " <handle> <harness>"
	record, err := team.ReadRecord(base, name)
	open := false
	if err == nil {
		if open, err = planSessionRestoreRecord(result, record, base, archived); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return sessionRemoveRefuse(ExitActionRequired, "team_record_unreadable", "Read the team record of session %q: %v. Inspect it with %s", name, err, newWakeRemedy("amq", "team", "list", "--root", base))
	}
	if result.DryRun {
		result.Outcome = "would_restore"
		return nil
	}

	admission, err := admitZapGate(base)
	if err != nil {
		return err
	}
	defer admission.Release()
	if open {
		if _, err := team.OpenRestoredRecord(base, name); err != nil {
			return sessionRemoveRefuse(ExitActionRequired, "team_record_open_failed", "Session %q was not restored, because its team record did not open: %v", name, err)
		}
		result.TeamRecord = "open"
	}
	afterSessionRestoreRecordOpen()
	archiveRel, err := filepath.Rel(base, result.ArchivePath)
	if err == nil {
		err = errors.Join(child.VerifyBase(), child.Close())
	}
	if err == nil {
		err = baseRoot.RenameNoReplace(archiveRel, name)
	}
	if err != nil {
		if open {
			closed, closeErr := team.CloseRemovedRecord(base, name)
			if err = errors.Join(err, closeErr); closeErr == nil {
				result.TeamRecord = closed.State
			}
		}
		return sessionRemoveRefuse(ExitActionRequired, "restore_failed", "Session %q was not restored: %v. Then run %s again.", name, err, sessionRestoreCommand(base, name, "--archive", archive))
	}
	result.Outcome = "restored"
	if err := baseRoot.SyncDirChain(filepath.Dir(archiveRel)); err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "restore_sync_failed", "Session %q is restored at %s, but directory sync failed: %v", name, result.Path, err)
	}
	return nil
}

func countSessionRestore(result *sessionRestoreResult, archive *fsq.DeliveryRoot, name string) error {
	unread, err := sessionRemoveUnread(archive.Base(), reservedHumanHandle, name)
	if err != nil {
		return err
	}
	result.UserUnread = len(unread)
	if result.DeadLetters, result.ArmedFollowUps, err = countSessionRemoveRetained(archive); err != nil {
		return err
	}
	_, reduced, err := thread.ScanObligations([]thread.ScanRoot{{Session: name, Root: archive.Base()}}, time.Time{}, nil)
	if err != nil {
		return err
	}
	for _, obligation := range reduced.Obligations {
		if obligation.ClosedBy == nil {
			continue
		}
		if withdrawal, ok := thread.OwnerWithdrawalFrom(obligation.ClosedBy); ok && withdrawal.Reason == sessionRemoveWithdrawalReason(name) {
			result.WithdrawnRequests++
		}
	}
	return nil
}

// planSessionRestoreRecord reports whether the restore opens the team record.
// A record that was already closed when the session was archived stays closed.
func planSessionRestoreRecord(result *sessionRestoreResult, record team.Record, base string, archived time.Time) (bool, error) {
	created, _ := time.Parse(time.RFC3339, record.CreatedUTC)
	if archived.Before(created) {
		return false, sessionRemoveRefuse(ExitActionRequired, "archive_predates_team", "Archive %s is older than the team that now owns the name %q, so it is not an archive of that team. %s shows the newest archive.", result.ArchivePath, record.Session, sessionRestoreCommand(base, record.Session, "--dry-run"))
	}
	result.TeamRecord = record.State
	open := false
	if record.State == "closed" {
		closed, _ := time.Parse(time.RFC3339, record.ClosedUTC)
		if archived.Truncate(time.Second).After(closed) {
			if record.Origin == team.OriginDeclared {
				result.Next = newWakeRemedy("amq", "team", "open", "--root", base, record.Session).String()
			}
			return false, nil
		}
		open = true
		if result.DryRun {
			result.TeamRecord = "would_open"
		}
	}
	if record.Origin == team.OriginDeclared {
		return open, nil // a declared team does not own the launch declaration of its project
	}
	result.Project = record.Repo
	result.Next = newWakeRemedy("amq", "launch", "--session", record.Session, "--resume-only").String()
	return open, checkSessionRestoreProject(result, record, base)
}

// checkSessionRestoreProject refuses a launched team whose project belongs to
// another team now: one project has one launch declaration.
func checkSessionRestoreProject(result *sessionRestoreResult, record team.Record, base string) error {
	again := sessionRestoreCommand(base, record.Session)
	listing, err := team.ReadAll(base)
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "team_records_unverified", "List the open teams of %s: %v", record.Repo, err)
	}
	for _, other := range listing.Teams {
		if other.Session != record.Session && other.State == "open" && other.Origin == team.OriginLaunched && other.InProject(record.Repo) {
			return sessionRemoveRefuse(ExitActionRequired, "project_held", "Open team %s holds project %s. End it first: %s. Then run %s again.", other.Name, record.Repo, team.EndSteps(base, other.Name), again)
		}
	}
	path := filepath.Join(record.Repo, setupConfigPath)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var declared launch.ProjectConfig
	if err == nil {
		declared, err = launch.ParseProjectConfig(path, data)
	}
	if err != nil {
		return sessionRemoveRefuse(ExitActionRequired, "project_declaration_unverified", "Read the launch declaration of team %s: %v. Correct %s, then run %s again.", record.Name, err, path, again)
	}
	if declared.DefaultSession == record.Session {
		return nil
	}
	remedy := fmt.Sprintf("Put the declaration of team %s back in that file", record.Name)
	if saved := filepath.Join(result.ArchivePath, "extensions", "teams", "fleet.json"); fileExists(saved) {
		remedy += ": " + newWakeRemedy("cp", "-i", saved, path).String()
	}
	return sessionRemoveRefuse(ExitActionRequired, "project_declaration_replaced", "%s now declares team %s, so team %s cannot be resumed from it. %s. Then run %s again.", path, declared.DefaultSession, record.Name, remedy, again)
}
