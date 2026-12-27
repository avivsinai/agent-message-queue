package board

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// Action is a copy-only command. The board never runs it. Argv is built only
// by the constructors below from validated values; a value that fails
// validation yields no action, never a weakened one.
type ActionPurpose string

const (
	ActionContext       ActionPurpose = "context"
	ActionOwnerMutation ActionPurpose = "owner_mutation"
)

type Action struct {
	Purpose ActionPurpose `json:"purpose"`
	Label   string        `json:"label"`
	Argv    []string      `json:"argv"`
	Command string        `json:"command"`
	project bool
	root    string
	session string
}

const projectFolderHint = "Run from the project folder"

func (a Action) ProjectHint() string {
	if a.project {
		return projectFolderHint
	}
	return ""
}

func (a Action) commandWithHint() string {
	if hint := a.ProjectHint(); hint != "" {
		return a.Command + " (" + hint + ")"
	}
	return a.Command
}

// seatActorLiteral is the fixed POSIX parameter expansion ClaimBead appends
// for --actor so a seat claims under its AMQ handle and fails closed rather
// than falling back to a shared git/OS identity when AM_ME is unset.
const (
	seatActorLiteral = `"${AM_ME:?set AM_ME}"`
	seatClaimExec    = `exec bd --actor "${AM_ME:?set AM_ME}" "$@"`
)

const reservedHuman = thread.HumanHandle

var (
	messageIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,255}$`)
	labelRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)
)

func newAction(label string, argv ...string) Action {
	return Action{Purpose: ActionContext, Label: label, Argv: argv, Command: Quote(argv)}
}

func newProjectAction(sessionRoot, session, me, label string, argv ...string) Action {
	return newProjectActionCached(projectIdentityCache{}, sessionRoot, session, me, label, argv...)
}

func newProjectActionCached(identities projectIdentityCache, sessionRoot, session, me, label string, argv ...string) Action {
	action := newAction(label, argv...)
	action.Command = projectCommandCached(identities, sessionRoot, session, me, argv)
	action.project = true
	return action
}

type projectIdentityCache struct {
	tokens   map[string]string
	identity func(string) (string, error)
}

func newProjectIdentityCache() projectIdentityCache {
	return projectIdentityCache{tokens: map[string]string{}, identity: fsq.StableTreeIdentity}
}

func projectIdentityTokenCached(identities projectIdentityCache, sessionRoot, session string) string {
	if !filepath.IsAbs(sessionRoot) || hasControl(sessionRoot) {
		return "unavailable"
	}
	root := sessionRoot
	if session != "" {
		root = filepath.Dir(sessionRoot)
	}
	key := root
	if token, ok := identities.tokens[key]; ok {
		return token
	}
	identityLookup := identities.identity
	if identityLookup == nil {
		identityLookup = fsq.StableTreeIdentity
	}
	identity, err := identityLookup(root)
	if err != nil {
		identity = "unavailable"
	}
	if identities.tokens != nil {
		identities.tokens[key] = identity
	}
	return identity
}

func wrapProjectCommand(sessionRoot, session, me, command string) string {
	return wrapProjectCommandMode(projectIdentityCache{}, sessionRoot, session, me, command, false)
}

func wrapProjectCommandMode(identities projectIdentityCache, sessionRoot, session, me, command string, isolated bool) string {
	envArgv := []string{"amq", "env"}
	if session != "" {
		envArgv = append(envArgv, "--session", session)
	}
	if me != "" {
		envArgv = append(envArgv, "--me", me)
	}
	envArgv = append(envArgv, "--shell", "sh")
	identity := Quote([]string{projectIdentityTokenCached(identities, sessionRoot, session)})
	failure := `{ printf '%s\n' 'run this from the project folder, or the board is stale: refresh it' >&2; exit 3; }`
	if isolated {
		check := `{ (eval "$amq_context" && [ "$AM_BASE_ROOT_ID" = ` + identity + ` ]) || ` + failure + `; }`
		return `(unset AM_ROOT AM_BASE_ROOT AM_SESSION AM_ROOT_ID AM_BASE_ROOT_ID AMQ_GLOBAL_ROOT; amq_context="$(` + Quote(envArgv) + `)" && ` + check + ` && ` + command + ")"
	}
	check := `{ [ "$AM_BASE_ROOT_ID" = ` + identity + ` ] || ` + failure + `; }`
	return `(unset AM_ROOT AM_BASE_ROOT AM_SESSION AM_ROOT_ID AM_BASE_ROOT_ID AMQ_GLOBAL_ROOT; amq_context="$(` + Quote(envArgv) + `)" && eval "$amq_context" && ` + check + ` && ` + command + ")"
}

func projectCommand(sessionRoot, session, me string, argv []string) string {
	return projectCommandCached(projectIdentityCache{}, sessionRoot, session, me, argv)
}

func projectCommandCached(identities projectIdentityCache, sessionRoot, session, me string, argv []string) string {
	return wrapProjectCommandMode(identities, sessionRoot, session, me, Quote(argv), false)
}

// projectCommandIsolated verifies the project in a nested shell. Commands
// that refuse to run inside their target session must not inherit its route.
func projectCommandIsolated(sessionRoot, session, me string, argv []string) string {
	return wrapProjectCommandMode(projectIdentityCache{}, sessionRoot, session, me, Quote(argv), true)
}

// Quote renders argv as one POSIX shell line. Elements outside a safe
// character set are single-quoted, with ' written as '\”. Validation rejects
// control characters before any value reaches argv, so no line ends inside a
// quote.
func Quote(argv []string) string {
	return boardcontract.Quote(argv)
}

func validHandle(h string) bool { return fsq.ValidateHandle(h) == nil }

func validMessageID(id string) bool {
	return messageIDRe.MatchString(id) && !strings.Contains(id, "..")
}

func validThread(t string) bool {
	return t != "" && len(t) <= 256 && !hasControl(t) && !strings.HasPrefix(t, "-")
}

// AnswerActions builds "complete" and "acknowledge" for an obligation owed by
// the reserved human. Questions reply from the original owner mailbox. Other
// requests use the recorded completion recipe and destination.
// Each option, a label format.ParseDecision accepted, adds first one
// "complete" whose body is the label.
func AnswerActions(o *ObligationFacts, peers map[string]bool, sourceRoot string, options ...string) ([]Action, *QuestionPlan, string) {
	return answerActionsCached(projectIdentityCache{}, o, peers, sourceRoot, options...)
}

func answerActionsCached(identities projectIdentityCache, o *ObligationFacts, peers map[string]bool, sourceRoot string, options ...string) ([]Action, *QuestionPlan, string) {
	if o != nil && o.CompletionKind == format.KindAnswer {
		plan, reason := questionPlan(o, peers, sourceRoot)
		if reason != "" {
			return nil, nil, reason
		}
		var actions []Action
		for _, option := range options {
			actions = append(actions, plan.copy(identities, "answer "+option, format.KindAnswer, option))
		}
		actions = append(actions, plan.copy(identities, "complete: answer "+o.Destination.Handle, format.KindAnswer, ""))
		return append(actions, plan.copy(identities, "acknowledge: the card stays", format.KindStatus, "")), &plan, ""
	}

	route, blocked := answerRoute(o, peers)
	if blocked != "" {
		return nil, nil, blocked
	}
	d := o.Destination
	build := func(label, kind string, labels []string, body string) (Action, bool) {
		if !format.IsValidKind(kind) {
			return Action{}, false
		}
		argv := append([]string{"amq", "send"}, route...)
		argv = append(argv, "--me", reservedHuman, "--to", d.Handle, "--thread", o.Thread, "--refs", o.OpenerID, "--kind", kind)
		if len(labels) > 0 {
			for _, l := range labels {
				if !labelRe.MatchString(l) {
					return Action{}, false
				}
			}
			argv = append(argv, "--labels", strings.Join(labels, ","))
		}
		notify := thread.CompletionNotify(labels)
		if kind == format.KindStatus && notify == "" {
			notify = format.NotifyPassive
		}
		if notify != "" {
			argv = append(argv, "--notify", notify)
		}
		argv = append(argv, "--body", body)
		return newProjectActionCached(identities, sourceRoot, o.OwnerSession, reservedHuman, label, argv...), true
	}
	var out []Action
	for _, option := range options {
		if a, ok := build("answer "+option, o.CompletionKind, o.CompletionLabels, option); ok {
			out = append(out, a)
		}
	}
	if a, ok := build("complete: answer "+d.Handle, o.CompletionKind, o.CompletionLabels, "-"); ok {
		out = append(out, a)
	}
	if a, ok := build("acknowledge: the card stays", o.AcknowledgeKind, nil, "-"); ok {
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, nil, "the request's kind has no answer command"
	}
	if o.CompletionKind != format.KindReviewResponse {
		return out, nil, ""
	}
	// A review request is also answered on the page: the page runs the same
	// send as its copied answer command, with the owner's words on stdin.
	for _, a := range out {
		if a.Label != "complete: answer "+d.Handle {
			continue
		}
		plan, reason := questionPlan(o, peers, sourceRoot)
		if reason != "" {
			break
		}
		plan.review = slices.Clone(a.Argv)
		return out, &plan, ""
	}
	return out, nil, ""
}

// QuestionPlan binds an original message to the mailbox in which the owner
// received it. AMQ derives the reply destination and lineage from that original.
type QuestionPlan struct {
	Obligation      ObligationFacts
	Root            string
	DecisionContext json.RawMessage
	// review is the argv of a review request's copied answer command, or nil
	// for a question.
	review []string
}

// IsReview reports a plan that answers a review request.
func (p QuestionPlan) IsReview() bool { return p.review != nil }

// ReviewArgv is the review's copied answer command with --json: the send the
// page runs, with the owner's words on stdin.
func (p QuestionPlan) ReviewArgv() []string { return append(slices.Clone(p.review), "--json") }

// OpenerKind is the kind of the message the plan answers.
func (p QuestionPlan) OpenerKind() string {
	if p.IsReview() {
		return format.KindReviewRequest
	}
	return format.KindQuestion
}

func questionPlan(o *ObligationFacts, peers map[string]bool, root string) (QuestionPlan, string) {
	if o == nil || o.Destination == nil {
		return QuestionPlan{}, "the request's reply route is unreadable"
	}
	d := o.Destination
	if !validMessageID(o.OpenerID) || !validThread(o.Thread) || !validHandle(d.Handle) ||
		(o.OwnerSession != "" && !validHandle(o.OwnerSession)) || (d.Session != "" && !validHandle(d.Session)) {
		return QuestionPlan{}, "the request's message id, thread or route is invalid"
	}
	if d.Project != "" && !peers[d.Project] {
		return QuestionPlan{}, "the requester's project is not a configured peer"
	}
	if !filepath.IsAbs(root) || hasControl(root) {
		return QuestionPlan{}, "the owner's mailbox root is unknown"
	}
	return QuestionPlan{Obligation: *o, Root: filepath.Clean(root)}, ""
}

func (p QuestionPlan) reply(kind string) []string {
	argv := []string{"amq", "reply", "--me", reservedHuman, "--id", p.Obligation.OpenerID, "--kind", kind}
	if kind == format.KindStatus {
		argv = append(argv, "--notify", format.NotifyPassive)
	}
	return append(argv, "--body", "-")
}

func (p QuestionPlan) AnswerArgv() []string      { return p.argv(format.KindAnswer) }
func (p QuestionPlan) AcknowledgeArgv() []string { return p.argv(format.KindStatus) }
func (p QuestionPlan) OverruleArgv() []string    { return p.argv(format.KindTodo) }
func (p QuestionPlan) DecisionArgv() []string    { return p.argv(format.KindDecision) }
func (p QuestionPlan) argv(kind string) []string {
	return append(p.reply(kind), "--json")
}

func (p QuestionPlan) copy(identities projectIdentityCache, label, kind, option string) Action {
	a := newOwnerAction(label, p.reply(kind)...)
	cmd := a.Command
	if option != "" {
		cmd = "printf '%s' " + Quote([]string{option}) + " | " + cmd
	}
	a.Command = wrapProjectCommandMode(identities, p.Root, p.Obligation.OwnerSession, reservedHuman, cmd, false)
	a.project = true
	return a
}

// baseRootRequesterReason is why a request from the base root has no answer
// command: no --session value names the base root.
const baseRootRequesterReason = "the requester is in the base root, which --session cannot name"

// answerRoute is the --project/--session route of an answer to o, or why no
// command can carry one.
func answerRoute(o *ObligationFacts, peers map[string]bool) ([]string, string) {
	if o == nil {
		return nil, "no reply route is recorded"
	}
	d := o.Destination
	if d == nil {
		return nil, "the request's reply route is unreadable"
	}
	if !validHandle(d.Handle) || !validMessageID(o.OpenerID) || !validThread(o.Thread) {
		return nil, "the requester's handle, the message id or the thread cannot go in a command"
	}
	route := []string{}
	switch {
	case d.Project != "":
		if !peers[d.Project] {
			return nil, "the requester's project " + clean(d.Project) + " is not a configured peer"
		}
		route = append(route, "--project", d.Project)
		if d.Session != "" {
			if !validHandle(d.Session) {
				return nil, "the requester's session name cannot go in a command"
			}
			route = append(route, "--session", d.Session)
		}
	case d.Session == "":
		return nil, baseRootRequesterReason
	default:
		if !validHandle(d.Session) {
			return nil, "the requester's session name cannot go in a command"
		}
		route = append(route, "--session", d.Session)
	}
	return route, ""
}

// MessageAgent builds a send to one agent of a session or the base root.
func MessageAgent(baseRoot, session, handle string) (Action, bool) {
	if !validHandle(handle) || (session != "" && !validHandle(session)) || !filepath.IsAbs(baseRoot) || hasControl(baseRoot) {
		return Action{}, false
	}
	argv := []string{"amq", "send"}
	if session != "" {
		argv = append(argv, "--session", session)
	}
	argv = append(argv, "--me", reservedHuman, "--to", handle, "--body", "-")
	sessionRoot := baseRoot
	if session != "" {
		sessionRoot = filepath.Join(baseRoot, session)
	}
	return newProjectAction(sessionRoot, session, reservedHuman, "message "+handle, argv...), true
}

// ReadOwnerMail builds the drain of the owner's unread mail in one session,
// with a limit that covers the unread count. With no session it drains the
// base root, which the project's default root routes to.
func ReadOwnerMail(sessionRoot, session string, unread int) (Action, bool) {
	if !filepath.IsAbs(sessionRoot) || hasControl(sessionRoot) || session != "" && !validHandle(session) || unread < 1 {
		return Action{}, false
	}
	return newProjectAction(sessionRoot, session, reservedHuman, "read mail", "amq", "drain", "--me", reservedHuman, "--limit", strconv.Itoa(unread), "--include-body"), true
}

// ShowThread builds the read-only thread inspection command.
func ShowThread(sessionRoot, session, thread string) (Action, bool) {
	if !filepath.IsAbs(sessionRoot) || hasControl(sessionRoot) || session != "" && !validHandle(session) || !validThread(thread) {
		return Action{}, false
	}
	return newProjectAction(sessionRoot, session, "", "show thread", "amq", "thread", "--id", thread, "--include-body"), true
}

// WakeCheck builds the read-only wake inspection for one seat: its dialog
// state, capability and repair facts, as the Details of a prompt wait. With
// no session it inspects a base-root seat, which the project's default root
// routes to.
func WakeCheck(sessionRoot, session, handle string) (Action, bool) {
	if !filepath.IsAbs(sessionRoot) || hasControl(sessionRoot) || session != "" && !validHandle(session) || !validHandle(handle) {
		return Action{}, false
	}
	return newProjectAction(sessionRoot, session, handle, "wake check", "amq", "wake", "check", "--me", handle, "--json", "--locate-seat"), true
}

// SessionList builds the read-only recovery inspection for an owner launch.
func SessionList(baseRoot, session string) (Action, bool) {
	if !filepath.IsAbs(baseRoot) || hasControl(baseRoot) || !validHandle(session) {
		return Action{}, false
	}
	return newProjectAction(filepath.Join(baseRoot, session), session, "", "session list", "amq", "session", "list", "--json"), true
}

// OpenPR builds `gh pr view` for a GitHub pull request ref.
func OpenPR(ref Ref) (Action, bool) {
	rest, ok := strings.CutPrefix(ref.ID, "github.com/")
	if ref.Kind != RefForge || !ok {
		return Action{}, false
	}
	repo, n, ok := strings.Cut(rest, "#")
	if !ok || !boardcontract.IsRepoSlug(repo) || strings.Trim(n, "0123456789") != "" || n == "" {
		return Action{}, false
	}
	return newAction("open PR", "gh", "pr", "view", n, "--repo", repo, "--web"), true
}

func validBeadDatabase(item Item, projectDatabase string) bool {
	return item.Ref.Kind == RefBead && item.Namespace != "" && projectDatabase != "" && item.Namespace == projectDatabase
}

// projectBeadCommand runs bd from the verified project root with no ambient
// database override. AM_BASE_ROOT is set and checked by wrapProjectCommand.
func projectBeadCommand(sessionRoot, session, me, command string) string {
	return wrapProjectCommand(sessionRoot, session, me, `(unset BEADS_DIR BEADS_DB; cd -P -- "${AM_BASE_ROOT:?}/.." && `+command+`)`)
}

// ShowBeadProject builds a read-only bead command only when the item belongs
// to the database acquisition discovered for this project. bd rediscovers that
// database from the verified project root; its private path is never printed.
func ShowBeadProject(sessionRoot, session string, item Item, projectDatabase string, known map[string]string) (Action, bool) {
	id := item.Ref.ID
	if !validBeadDatabase(item, projectDatabase) || !validProjectRoute(sessionRoot, session) {
		return Action{}, false
	}
	if _, ok := known[id]; !ok || !boardcontract.IsBeadID(id) {
		return Action{}, false
	}
	argv := []string{"bd", "--readonly", "--sandbox", "show", id}
	action := newProjectAction(sessionRoot, session, "", "show bead", argv...)
	action.Command = projectBeadCommand(sessionRoot, session, "", Quote(argv))
	return action, true
}

// ClaimBeadProject builds an actor-bound claim only for the acquired project
// database. The database path stays in private source identity.
func ClaimBeadProject(sessionRoot, session string, item Item, projectDatabase string, known map[string]string) (Action, bool) {
	id := item.Ref.ID
	if !validBeadDatabase(item, projectDatabase) || !validProjectRoute(sessionRoot, session) {
		return Action{}, false
	}
	if _, ok := known[id]; !ok || !boardcontract.IsBeadID(id) {
		return Action{}, false
	}
	suffix := []string{"update", id, "--claim"}
	argv := append([]string{"sh", "-c", seatClaimExec, "sh"}, suffix...)
	command := "bd --actor " + seatActorLiteral + " " + Quote(suffix)
	action := Action{Purpose: ActionContext, Label: "claim bead", Argv: argv, Command: projectBeadCommand(sessionRoot, session, "", command), project: true, root: sessionRoot, session: session}
	return action, true
}

func validProjectRoute(sessionRoot, session string) bool {
	return filepath.IsAbs(sessionRoot) && !hasControl(sessionRoot) && (session == "" || validHandle(session))
}

const beadDatabaseActionRefused = "bead database is not verified for this project"

// projectBeadDatabase returns the one database acquisition discovered for the
// project. Different bead sources are ambiguous and authorize no command.
func projectBeadDatabase(results []NamedResult) (string, bool) {
	database, found := "", false
	for _, result := range results {
		if result.Name != "beads" {
			continue
		}
		if result.Result.Status != StatusOK || result.Result.ReadFailed || found && result.Result.Namespace != database {
			return "", false
		}
		database, found = result.Result.Namespace, true
	}
	return database, found
}

// BindClaudeList builds an owner command for opaque home and list references.
// ownerSteps adds the project route. Invalid command fields yield no action.
func BindClaudeList(labelKey []byte, home, list string) (Action, bool) {
	for _, v := range []string{home, list} {
		if v == "" || hasControl(v) || strings.HasPrefix(v, "-") || strings.HasPrefix(v, "container:") && !claudeContainerRef.MatchString(v) {
			return Action{}, false
		}
	}
	home = publicClaudeBindingRef(labelKey, claudeHomeRefSource, home)
	list = claudeBindingRef(claudeTasksSource, list)
	label := "Bind Claude task list " + list + " in " + home
	return newOwnerAction(label, "amq-board", "bind-claude-list", "--home", home, "--list", list), true
}

func newOwnerAction(label string, argv ...string) Action {
	action := newAction(label, argv...)
	action.Purpose = ActionOwnerMutation
	return action
}
func (a Action) IsContext() bool {
	return a.Purpose == ActionContext && len(a.Argv) > 0 && a.Command != ""
}
