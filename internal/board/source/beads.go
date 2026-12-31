package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Beads reads the project's beads through `bd --readonly --sandbox` only:
// --readonly blocks writes and --sandbox disables Dolt auto-push. The board
// never writes a bead.
type Beads struct {
	// Humans are assignee names that belong to the board owner.
	Humans []string
	// GitHubRepo is the single configured "owner/repo"; with none, a bead's
	// external_ref yields no same-work relation.
	GitHubRepo string
}

func (Beads) Name() string { return "beads" }

func (Beads) Discover(env board.Env) (bool, board.Result) {
	ctx, cancel := context.WithTimeout(context.Background(), board.SourceTimeout)
	defer cancel()
	if _, err := env.LookPath("bd"); err != nil {
		return false, board.Result{Detail: "bd not on PATH", HomeAbsent: !namesBeadsHome(ctx, env)}
	}
	// bd owns database discovery: a sibling worktree and its main checkout
	// answer the same way, and an unrelated ancestor .beads is not ours to find.
	// Its structured no-database answer makes the unknown-directory exit distinct
	// from a database that exists but cannot be read.
	raw, err := env.Run.Run(ctx, env.Dir, []string{"bd", "--readonly", "--sandbox", "where", "--json"})
	if err == nil {
		return true, board.Result{}
	}
	var answer struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &answer) == nil && answer.Error == "no_beads_directory" {
		return false, board.Result{Detail: "no beads home in this project", HomeAbsent: !namesBeadsHome(ctx, env)}
	}
	return true, board.Result{}
}

// namesBeadsHome says whether BEADS_DIR or a .beads entry names a home for the
// project. bd gives the same no-database answer when that home is broken, such
// as a redirect to a folder that is gone, and that is a failure. It looks where
// bd looks: from the project folder up to the first folder with a .git entry,
// the root of a worktree or of a submodule, or outside Git up to the user's
// home folder, then in the main checkout. A git command that fails leaves the
// answer open, so it is not "no home".
func namesBeadsHome(ctx context.Context, env board.Env) bool {
	if os.Getenv("BEADS_DIR") != "" {
		return true
	}
	worktrees, err := listedWorktrees(ctx, env)
	if err != nil && !OutsideGit(err) {
		return true
	}
	resolve := func(path string) string {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			return resolved
		}
		return path
	}
	exists := func(path ...string) bool {
		_, err := os.Lstat(filepath.Join(path...))
		return !errors.Is(err, fs.ErrNotExist)
	}
	home, _ := os.UserHomeDir()
	home = resolve(home)
	dir := resolve(env.Dir)
	dirs := []string{dir}
	for parent := filepath.Dir(dir); !exists(dir, ".git") && dir != home && parent != dir; parent = filepath.Dir(dir) {
		dir = parent
		dirs = append(dirs, dir)
	}
	if len(worktrees) > 0 {
		main := resolve(worktrees[0])
		dirs = append(dirs, main)
		// A bare repository has no .git entry. Its home can lie beside it.
		if !exists(main, ".git") {
			dirs = append(dirs, filepath.Dir(main))
		}
	}
	return slices.ContainsFunc(dirs, func(dir string) bool {
		if dir == home {
			// bd also keeps its own state in ~/.beads, which is no home.
			return exists(dir, ".beads", "metadata.json") || exists(dir, ".beads", "redirect")
		}
		return exists(dir, ".beads")
	})
}

// Read lists every bead, closed included, bound to the database bd reports
// so a worktree and the main checkout share one namespace.
func (b Beads) Read(ctx context.Context, env board.Env) board.Result {
	namespace, err := beadsNamespace(ctx, env)
	if err != nil {
		prefix := "beads backend path unavailable"
		switch {
		case errors.Is(err, errBeadsBackendCommand):
			prefix = "beads backend command failed"
		case errors.Is(err, errBeadsIdentityUnreadable):
			prefix = "beads backend identity unreadable"
		}
		return board.Result{Status: board.StatusDegraded, ObservedAt: env.Now(), ReadFailed: true, Detail: board.PublicCommandDetail(prefix, err), Coverage: board.Coverage{Unresolved: 1}, Feeds: beadsFeeds}
	}
	out, err := env.Run.Run(ctx, env.Dir, []string{"bd", "--readonly", "--sandbox", "list", "--json", "--all", "--limit", "0"})
	result := b.Build(out, err, env.Now())
	if err == nil {
		after, err := beadsNamespace(ctx, env)
		if err != nil || after != namespace {
			result.Status = board.StatusDegraded
			result.Detail = "beads backend changed during acquisition"
			result.ReadFailed = true
			result.Items = nil
			result.Coverage.Unresolved++
			return result
		}
		result.Namespace = namespace
	}
	return result
}

var (
	errBeadsBackendCommand     = errors.New("beads backend command failed")
	errBeadsIdentityUnreadable = errors.New("beads backend identity unreadable")
)

func beadsNamespace(ctx context.Context, env board.Env) (string, error) {
	raw, err := env.Run.Run(ctx, env.Dir, []string{"bd", "--readonly", "--sandbox", "info", "--json"})
	if err != nil {
		return "", errors.Join(errBeadsBackendCommand, err)
	}
	var info struct {
		DatabasePath string `json:"database_path"`
	}
	if err = json.Unmarshal(raw, &info); err != nil {
		return "", errors.Join(errBeadsIdentityUnreadable, err)
	}
	if info.DatabasePath == "" {
		return "", errBeadsIdentityUnreadable
	}
	path, err := filepath.Abs(info.DatabasePath)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

// ResolveBeads looks up bead ids that are not in the open set, so a closed
// bead mentioned elsewhere keeps its identity.
func (Beads) ResolveBeads(ctx context.Context, env board.Env, ids []string) (map[string]string, error) {
	argv := []string{"bd", "--readonly", "--sandbox", "list", "--all", "--id", strings.Join(ids, ","), "--json", "--brief", "--limit", "0"}
	out, err := env.Run.Run(ctx, env.Dir, argv)
	if err != nil {
		return nil, err
	}
	rows, err := parseBeadRows(out)
	if err != nil {
		return nil, err
	}
	found := map[string]string{}
	for _, r := range rows {
		if _, ok := board.Bead(r.ID); ok {
			found[r.ID] = r.Status
		}
	}
	return found, nil
}

var beadsFeeds = []board.Column{board.ColumnWaiting, board.ColumnInFlight, board.ColumnBlocked, board.ColumnUnclaimed}

type beadRow struct {
	ID             string   `json:"id"`
	Title          string   `json:"title"`
	Status         string   `json:"status"`
	IssueType      string   `json:"issue_type"`
	Priority       *int     `json:"priority"`
	Assignee       string   `json:"assignee"`
	UpdatedAt      string   `json:"updated_at"`
	StartedAt      string   `json:"started_at"`
	ClosedAt       string   `json:"closed_at"`
	LeaseExpiresAt string   `json:"lease_expires_at"`
	ExternalRef    string   `json:"external_ref"`
	Parent         string   `json:"parent"`
	Description    string   `json:"description"`
	Notes          string   `json:"notes"`
	Labels         []string `json:"labels"`
	Dependencies   []struct {
		IssueID     string `json:"issue_id"`
		DependsOnID string `json:"depends_on_id"`
		Type        string `json:"type"`
	} `json:"dependencies"`
}

func parseBeadRows(data []byte) ([]beadRow, error) {
	var rows []beadRow
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

const beadsSchemaRecoveryGuidance = "; if the tracker schema differs, one designated seat must migrate and push the shared tracker; every other seat keeps its current bd and pulls (COOP.md#tracker-schema-upgrade)"

// Build maps one `bd list --json` output into a result. It is pure.
func (b Beads) Build(out []byte, runErr error, now time.Time) board.Result {
	res := board.Result{Status: board.StatusOK, ObservedAt: now, Feeds: beadsFeeds}
	if runErr != nil {
		res.ReadFailed = true
		res.Status, res.Detail = board.StatusDegraded, board.PublicCommandDetail("bd list failed", runErr)+beadsSchemaRecoveryGuidance
		return res
	}
	rows, err := parseBeadRows(out)
	if err != nil {
		res.ReadFailed = true
		res.Status, res.Detail = board.StatusDegraded, "bd list output unreadable"
		return res
	}
	humans := map[string]bool{reservedHuman: true}
	for _, h := range b.Humans {
		humans[h] = true
	}
	byID := map[string]beadRow{}
	res.BeadIDs = map[string]string{}
	for _, r := range rows {
		if _, ok := board.Bead(r.ID); !ok {
			res.Coverage.Skipped++
			continue
		}
		byID[r.ID] = r
		res.BeadIDs[r.ID] = r.Status
	}
	ids := make([]string, 0, len(byID))
	for id := range byID {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		r := byID[id]
		if it, ok := b.item(r, byID, humans); ok {
			res.Items = append(res.Items, it)
		}
	}
	if res.Coverage.Skipped > 0 {
		res.Coverage.Detail = fmt.Sprintf("%d beads with an invalid id", res.Coverage.Skipped)
	}
	return res
}

func (b Beads) item(r beadRow, byID map[string]beadRow, humans map[string]bool) (board.Item, bool) {
	ref, _ := board.Bead(r.ID)
	convention := readBeadConvention(r)
	owner := beadOwner(r.Assignee, humans)
	if convention.Human {
		// The native human label decides who the task belongs to, whatever
		// the assignee field says: the open task is the owner's to do.
		owner = board.Owner{Kind: board.OwnerHuman, Display: "you"}
	}
	updated, _ := time.Parse(time.RFC3339Nano, r.UpdatedAt)
	started, _ := time.Parse(time.RFC3339Nano, r.StartedAt)
	it := board.Item{
		Ref:        ref,
		Title:      r.Title,
		Owner:      owner,
		BeadCards:  &convention,
		WaitsOn:    []board.Owner{},
		UpdatedAt:  updated,
		Structural: true,
		Relations:  []board.Relation{},
		Evidence:   []board.Evidence{{Field: "status", Value: r.Status, At: updated}},
	}
	if r.Priority != nil {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "priority", Value: "P" + strconv.Itoa(*r.Priority), At: updated})
	}
	if r.IssueType != "" {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "issue_type", Value: r.IssueType, At: updated})
	}
	if !started.IsZero() {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "started_at", Value: r.StartedAt, At: started})
	}
	// Every bead carries its one-sentence summary; only open work carries its
	// full prose, which keeps a project's closed history out of every snapshot.
	if sentence := board.Sentence(r.Description); sentence != "" {
		it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldSummary, Text: sentence, At: updated})
	}
	if convention.Door != "" {
		it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldDoor, Value: convention.Door, At: updated})
	}
	if convention.PlainLine != "" {
		it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldPlainLine, Text: convention.PlainLine, At: updated})
	}
	if r.Status != "closed" {
		if r.Description != "" {
			it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldDescription, Text: r.Description, At: updated})
		}
		if r.Notes != "" {
			it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldNotes, Text: r.Notes, At: updated})
		}
	}

	var blockers []string
	for _, d := range r.Dependencies {
		to, ok := board.Bead(d.DependsOnID)
		if !ok || d.DependsOnID == r.ID {
			continue
		}
		it.Relations = append(it.Relations, board.Relation{Kind: board.RelationRelated, To: to, Basis: d.Type})
		if d.Type == "blocks" {
			if blocker, open := byID[d.DependsOnID]; open && blocker.Status != "" && blocker.Status != "closed" {
				blockers = append(blockers, d.DependsOnID)
				it.Evidence = append(it.Evidence, board.Evidence{Field: "open_blocker", Value: d.DependsOnID, At: updated})
				it.WaitsOn = append(it.WaitsOn, beadOwner(blocker.Assignee, humans))
			}
		}
	}
	// A bead's parent epic is not same work; it names the epic the bead is
	// part of (an epic is not a card; children say "Part of: <title> (<d>
	// of <t> done)"). The board
	// reads the relation only when the parent is in the snapshot.
	if p, ok := board.Bead(r.Parent); ok && r.Parent != r.ID {
		if _, known := byID[r.Parent]; known {
			it.Relations = append(it.Relations, board.Relation{Kind: board.RelationRelated, To: p, Basis: "parent-child"})
		}
	}
	if n, ok := strings.CutPrefix(r.ExternalRef, "gh-"); ok && b.GitHubRepo != "" {
		if num, err := strconv.Atoi(n); err == nil {
			if to, ok := board.GitHubRepoRef(b.GitHubRepo, num); ok {
				it.Relations = append(it.Relations, board.Relation{Kind: board.RelationSameWork, To: to, Basis: "external_ref"})
			}
		}
	}

	since := updated
	switch {
	case r.Status == "blocked" || ((r.Status == "open" || r.Status == "in_progress") && len(blockers) > 0):
		it.State = board.StateBlocked
		text := "bead blocked"
		if len(blockers) > 0 {
			text = "blocked by " + strings.Join(blockers, ", ")
		}
		it.Reason = board.Reason{Field: "status", Text: text, Since: since}
	case r.Status == "closed":
		// A closed bead is done since its recorded close time; without one,
		// since is updated_at, which bd also sets when it closes a bead.
		it.State = board.StateDone
		if closed, err := time.Parse(time.RFC3339Nano, r.ClosedAt); err == nil {
			since = closed
			it.Evidence = append(it.Evidence, board.Evidence{Field: "closed_at", Value: r.ClosedAt, At: closed})
		}
		it.Reason = board.Reason{Field: "status", Text: "bead closed", Since: since}
	case r.Status != "closed" && convention.Human && (r.Status == "open" || r.Status == "in_progress"):
		// The go for a one-way door stays a question; this state only places
		// the card in Needs you.
		it.State = board.StateNeedsHuman
		it.Reason = board.Reason{Field: "labels", Text: "this task is yours to do", Since: since}
	case r.IssueType == "decision" && (r.Status == "open" || r.Status == "in_progress" && owner.Kind == board.OwnerHuman):
		// An open decision is the owner's to make. In progress, it is the
		// owner's only when a human holds it; an agent that holds it may be
		// writing the decision record, which is that agent's work.
		it.State = board.StateNeedsHuman
		it.Reason = board.Reason{Field: "issue_type", Text: "decision waits on you", Since: since}
	case r.Status == "in_progress":
		it.State = board.StateActive
		if !started.IsZero() {
			since = started
		}
		if leaseExp, err := time.Parse(time.RFC3339Nano, r.LeaseExpiresAt); err == nil {
			it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldLeaseExpiresAt, Value: r.LeaseExpiresAt, At: leaseExp.UTC()})
		}
		it.Reason = board.Reason{Field: "status", Text: "bead in progress", Since: since}
	case r.Status == "open" && owner.Kind != board.OwnerNone:
		it.State = board.StateQueued
		it.Reason = board.Reason{Field: "assignee", Text: "bead assigned, not started", Since: since}
	case r.Status == "open":
		it.State = board.StateOpenUnowned
		it.Reason = board.Reason{Field: "status", Text: "bead open, no assignee", Since: since}
	default:
		// deferred, closed, or a status this reader does not place.
		return board.Item{}, false
	}
	return it, true
}

// beadOwner maps an assignee: the owner's names are human, a valid AMQ handle
// is an agent, anything else is unmapped (never "no owner").
func beadOwner(assignee string, humans map[string]bool) board.Owner {
	switch {
	case assignee == "":
		return board.Owner{Kind: board.OwnerNone}
	case humans[assignee]:
		return board.Owner{Kind: board.OwnerHuman, Display: assignee}
	case fsq.ValidateHandle(assignee) == nil:
		return board.Owner{Kind: board.OwnerAgent, Handle: assignee, Display: assignee}
	}
	return board.Owner{Kind: board.OwnerUnmapped, Display: assignee}
}

// plainLine is the text after the first "In plain words:" label. The label
// starts a line or follows a sentence of the same line; anywhere else the
// words are prose about the label.
func plainLine(description string) string {
	const label = "In plain words:"
	for _, line := range strings.Split(description, "\n") {
		line = strings.TrimSpace(line)
		if i := strings.Index(line, label); i == 0 || i > 0 && strings.HasSuffix(line[:i], ". ") {
			return strings.TrimSpace(line[i+len(label):])
		}
	}
	return ""
}

// The bead minimum reads two native facts (the `human` label bd human
// works on, and the assignee), one label pair (door:one-way|two-way) and
// one description line (the first "In plain words:" sentence). A missing
// or conflicting piece is a note on the card, never a floor problem.
func readBeadConvention(r beadRow) board.BeadCards {
	c := board.BeadCards{}
	for _, label := range r.Labels {
		switch label {
		case board.LabelHuman:
			c.Human = true
		case board.LabelDoorOneWay, board.LabelDoorTwoWay:
			if c.Door != "" && c.Door != strings.TrimPrefix(label, "door:") {
				c.Missing = append(c.Missing, "one door label (it has both)")
				c.Door = ""
				continue
			}
			c.Door = strings.TrimPrefix(label, "door:")
		}
	}
	c.PlainLine = plainLine(r.Description)
	if c.PlainLine == "" {
		c.Missing = append(c.Missing, "the plain line")
	}
	if !c.Human && r.Assignee == "" {
		c.Missing = append(c.Missing, "an owner (no human label, no assignee)")
	}
	if c.Door == "" {
		c.Missing = append(c.Missing, "door not stated")
	}
	return c
}
