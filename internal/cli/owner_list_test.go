package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	boardsource "github.com/avivsinai/agent-message-queue/internal/board/source"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// One project, written with the production writers, read by amq owner list
// and by the board's inbox: both show the same requests, with the same facts,
// in the same order.
func TestOwnerListMatchesTheBoard(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := ownerListProjects(t)
	payments, ops := filepath.Join(base, "payments"), filepath.Join(base, "ops")
	for _, root := range []string{payments, ops} {
		ensureSendSessionAgent(t, root, "builder")
		ensureSendSessionAgent(t, root, "user")
	}
	ensureSendSessionAgent(t, payments, "reviewer")
	answer := func(root, id string) {
		runSendJSONForTest(t, "--root", root, "--me", "user", "--to", "builder", "--kind", "answer", "--refs", id, "--body", "Keep it.", "--json")
	}
	old := time.Now().UTC().Add(-20 * 24 * time.Hour)
	// An open request older than the window stays listed, once, as older. It
	// is blocking, but as on the board the header counts it as older only.
	writeOwnerListQuestion(t, payments, "Old question nobody answered", old, func(h *format.Header) {
		h.Context = map[string]any{"decision": map[string]any{"options": []any{map[string]any{"label": "Yes"}, map[string]any{"label": "No"}}, "blocking": true, "door": "two-way"}}
	})
	// An old request answered after the window began is closed: the window
	// limits the reduction only, so every file is read.
	answer(payments, writeOwnerListQuestion(t, payments, "Old question answered late", old.Add(time.Minute), nil))
	// A permission-learning question shows only the options the owner may
	// pick here; the others are answered on the phone.
	publishOwnerListPermission(t, payments)
	// The owner's answer from another session closes the question: the
	// project is reduced once, not each root on its own.
	asked := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Question answered from ops", "--body", "Pick one.", "--json")
	answer(ops, asked["id"].(string))
	// A question to the other project's owner is not this owner's request,
	// though this project holds its sent copy.
	runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--project", "peer", "--kind", "question", "--subject", "Question to the other project's owner", "--body", "Pick one.", "--json")
	// A request owed by an agent does not wait on the owner.
	runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "reviewer", "--kind", "review_request", "--subject", "Review the retry change", "--body", "Please review.", "--json")
	decision := `{"decision":{"options":[{"label":"Keep"},{"label":"Drop"}],"recommended":"Keep","blocking":true,"door":"one-way","why":"The old table still serves reads."}}`
	runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Keep the old retry table or drop it?", "--body", "Pick one.", "--follow-up", "1h", "--context", decision, "--json")
	model := ownerListBoardModel(t, base)
	// A session folder that cannot be read is named, and the others still count.
	breakOwnerListSession(t, filepath.Join(base, "broken"))

	result := runOwnerListJSON(t, base)
	var boardFacts, cliFacts []string
	for _, item := range model.Inbox.Items {
		boardFacts = append(boardFacts, ownerListBoardFact(item, false))
	}
	if model.Inbox.Older != nil {
		for _, item := range model.Inbox.Older.Owner {
			boardFacts = append(boardFacts, ownerListBoardFact(item, true))
		}
	}
	var subjects []string
	for _, row := range result.Requests {
		cliFacts = append(cliFacts, ownerListCLIFact(row))
		subjects = append(subjects, row.Subject)
	}
	if !slices.Equal(cliFacts, boardFacts) {
		t.Fatalf("amq owner list and the board differ:\ncli:\n%s\nboard:\n%s", strings.Join(cliFacts, "\n"), strings.Join(boardFacts, "\n"))
	}
	want := []string{"Keep the old retry table or drop it?", "Permission learning: other", "Old question nobody answered"}
	if !slices.Equal(subjects, want) {
		t.Fatalf("requests = %q, want %q (blocking first, then oldest, older last)", subjects, want)
	}
	first, permission := result.Requests[0], result.Requests[1]
	if !first.Blocking || first.Door != format.DoorOneWay || first.ReplyBy == "" || first.Recommended != "Keep" || len(first.Options) != 2 || first.Older {
		t.Fatalf("blocking question = %+v", first)
	}
	if len(permission.Options) == 0 || slices.ContainsFunc(permission.Options, func(o format.DecisionOption) bool { return o.Label == permlearn.RememberOnlyDecisionLabel() }) {
		t.Fatalf("permission options = %+v, want the phone-only option hidden", permission.Options)
	}
	if older := result.Requests[2]; !older.Older || !older.Blocking || older.Door != "" || result.Open != 3 || result.Blocking != 1 || result.Older != 1 {
		t.Fatalf("counts open=%d blocking=%d older=%d, older row %+v", result.Open, result.Blocking, result.Older, result.Requests[2])
	}
	if rootID, err := resolveTreeIdentityToken(payments); err == nil && first.RootID != rootID {
		t.Fatalf("root_id = %q, want amq env's %q", first.RootID, rootID)
	}
	cov := result.Coverage
	broken := fsq.AgentInboxNew(filepath.Join(base, "broken"), "builder")
	if result.Schema != ownerRequestsSchema || cov.Roots != 4 || cov.Read != 3 || cov.Complete || len(cov.Skipped) != 1 || cov.Skipped[0].Path != broken {
		t.Fatalf("schema %q coverage = %+v", result.Schema, cov)
	}
	text, _ := captureOutput(t, func() error { return runOwner([]string{"list", "--root", base}) })
	// The text names the door and the id that amq reply --id needs.
	for _, line := range []string{"3 requests wait on you (1 blocking, 1 older). Coverage: 3 of 4 roots read, incomplete.", "  [question, blocking, one-way] Keep the old retry table or drop it? · from ", " · id " + first.ID + "\n", "    A) Keep (recommended)", "  Not read: " + broken + ": "} {
		if !strings.Contains(text, line) {
			t.Fatalf("text lacks %q:\n%s", line, text)
		}
	}
}

func TestOwnerListIncludesOnlyProvedFollowResults(t *testing.T) {
	payments := ownerListSession(t)
	created := runOwnerFollowJSON(t, "follow", "--root", payments, "--me", "builder", "--subject", "Ship the fix", "--json")
	followID := created["id"].(string)
	runOwnerFollowJSON(t, "follow", "--root", payments, "--me", "builder", "--subject", "Still working", "--json")
	rows := runOwnerFollowListJSON(t, payments, "builder")
	var followed thread.Follow
	for _, row := range rows {
		if row.Record.ID == followID {
			followed = row
		}
	}
	result := runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--thread", followed.Record.Thread, "--kind", "status", "--notify", "passive", "--labels", "done", "--refs", followID, "--subject", "Fix shipped", "--body", "done", "--json")
	listed := runOwnerListJSON(t, filepath.Dir(payments))
	if listed.Open != 0 || listed.Followed != 1 || len(listed.Follows) != 1 || listed.Follows[0].Record.ID != followID || listed.Follows[0].Result == nil || listed.Follows[0].Result.ID != result["id"] {
		t.Fatalf("owner list follows = %+v, count %d", listed.Follows, listed.Followed)
	}
}

// With nothing listed, a root that could not be read still makes the
// coverage incomplete: zero is not proof that nothing waits.
func TestOwnerListReportsAnUnreadRootWithNoRequest(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	breakOwnerListSession(t, filepath.Join(base, "broken"))
	// A stray file at the top of the base is not a session.
	if err := os.WriteFile(filepath.Join(base, ".DS_Store"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	result := runOwnerListJSON(t, base)
	if result.Open != 0 || result.Coverage.Complete || result.Coverage.Roots != 2 || result.Coverage.Read != 1 {
		t.Fatalf("result = %+v", result)
	}
	text, _ := captureOutput(t, func() error { return runOwner([]string{"list", "--root", base}) })
	if !strings.Contains(text, "No request waits on you. Coverage: 1 of 2 roots read, incomplete.") || !strings.Contains(text, "Not read: "+fsq.AgentInboxNew(filepath.Join(base, "broken"), "builder")+": ") {
		t.Fatalf("text = %q", text)
	}
}

// A message to or from the owner whose created time is not valid, whose
// earlier message is missing, or whose effect cannot be decided is named, and
// the coverage is incomplete. A question to the owner whose earlier message is
// gone still waits, so it is listed. A reply of the owner whose earlier message
// is gone can only close a request, and a gap in mail between two agents
// cannot change one: both leave the coverage complete.
func TestOwnerListReportsWhatItCannotJudge(t *testing.T) {
	missing, err := format.NewMessageID(time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	toReviewer := func(h *format.Header) { h.To, h.Thread = []string{"reviewer"}, "p2p/builder__reviewer" }
	for _, c := range []struct {
		name                                 string
		write                                func(payments string)
		open, skipped, unresolved, ambiguous int
		complete                             bool
	}{
		{"created time not valid", func(payments string) {
			writeOwnerListQuestion(t, payments, "Cannot be judged", now, func(h *format.Header) { h.Created = "yesterday" })
		}, 0, 1, 0, 0, false},
		{"question to the owner with earlier message missing", func(payments string) {
			writeOwnerListQuestion(t, payments, "Still waits", now, func(h *format.Header) { h.Refs = []string{missing} })
		}, 1, 0, 1, 0, false},
		// A later message still closes a request whose earlier message is gone.
		{"same question answered by the owner", func(payments string) {
			asked := writeOwnerListQuestion(t, payments, "Answered", now, func(h *format.Header) { h.Refs = []string{missing} })
			writeOwnerListQuestion(t, payments, "Answer", now.Add(time.Minute), func(h *format.Header) {
				h.From, h.To, h.Kind, h.Refs = "user", []string{"builder"}, format.KindAnswer, []string{missing, asked}
			})
		}, 0, 0, 2, 0, false},
		{"same question withdrawn by its requester", func(payments string) {
			asked := writeOwnerListQuestion(t, payments, "Withdrawn", now, func(h *format.Header) { h.Refs = []string{missing} })
			writeOwnerListQuestion(t, payments, "Withdrawn", now.Add(time.Minute), func(h *format.Header) {
				h.Kind, h.Labels, h.Refs = format.KindStatus, []string{"withdrawn"}, []string{missing, asked}
			})
		}, 0, 0, 2, 0, false},
		// Only with the earlier message counted as settled are there two
		// questions open when the owner answers without naming one.
		{"answer without refs that matches two questions", func(payments string) {
			writeOwnerListQuestion(t, payments, "Cleaned up", now, func(h *format.Header) { h.Refs = []string{missing} })
			writeOwnerListQuestion(t, payments, "Kept", now.Add(time.Minute), nil)
			writeOwnerListQuestion(t, payments, "Answer", now.Add(2*time.Minute), func(h *format.Header) {
				h.From, h.To, h.Kind = "user", []string{"builder"}, format.KindAnswer
			})
		}, 2, 0, 1, 1, false},
		{"owner reply with earlier message missing", func(payments string) {
			writeOwnerListQuestion(t, payments, "Owner reply", now, func(h *format.Header) {
				h.From, h.To, h.Kind, h.Refs = "user", []string{"builder"}, format.KindAnswer, []string{missing}
			})
		}, 0, 0, 1, 0, true},
		{"owner question with earlier message missing", func(payments string) {
			writeOwnerListQuestion(t, payments, "Owner question", now, func(h *format.Header) {
				h.From, h.To, h.Refs = "user", []string{"builder"}, []string{missing}
			})
		}, 0, 0, 1, 0, false},
		{"agent reply with earlier message missing", func(payments string) {
			writeOwnerListQuestion(t, payments, "Agent reply", now, func(h *format.Header) {
				toReviewer(h)
				h.Kind, h.Refs = format.KindAnswer, []string{missing}
			})
		}, 0, 0, 0, 0, true},
		{"todo forwarded before its parent was created", func(payments string) {
			parent := writeOwnerListQuestion(t, payments, "Parent todo", now, func(h *format.Header) {
				toReviewer(h)
				h.Kind = format.KindTodo
			})
			writeOwnerListQuestion(t, payments, "Forwarded todo", now.Add(-time.Minute), func(h *format.Header) {
				h.Kind, h.Thread, h.Refs = format.KindTodo, "p2p/builder__reviewer", []string{parent}
			})
		}, 0, 0, 0, 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			payments := ownerListSession(t)
			ensureSendSessionAgent(t, payments, "reviewer")
			c.write(payments)
			result := runOwnerListJSON(t, filepath.Dir(payments))
			cov := result.Coverage
			if result.Open != c.open || cov.Complete != c.complete || len(cov.Skipped) != c.skipped || len(cov.UnresolvedLineage) != c.unresolved || len(cov.Ambiguous) != c.ambiguous {
				t.Fatalf("result = %+v", result)
			}
		})
	}
}

// Agents write subjects: the text view passes no control byte to the
// owner's terminal, and it names an empty subject as amq thread open does.
func TestOwnerListTextView(t *testing.T) {
	payments := ownerListSession(t)
	runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Retry\x1b]0;owned\x07\x1b[2J table", "--body", "Pick one.", "--json")
	writeOwnerListQuestion(t, payments, "", time.Now().UTC(), nil)
	// The file name is a valid id; the header id is not checked against it.
	writeOwnerListQuestion(t, payments, "Odd id", time.Now().UTC(), func(h *format.Header) { h.ID = "odd\x1b]0;owned\x07id" })
	text, _ := captureOutput(t, func() error { return runOwner([]string{"list", "--root", filepath.Dir(payments)}) })
	if strings.ContainsFunc(text, func(r rune) bool { return r != '\n' && format.IsControl(r) }) || !strings.Contains(text, "Retry") || !strings.Contains(text, "] (no subject) · from ") {
		t.Fatalf("text = %q", text)
	}
}

// A session that the command does not read is named, so the coverage is
// incomplete: one with a legacy name, and one whose agents entry is a link
// or a file.
func TestOwnerListNamesSessionsItDoesNotRead(t *testing.T) {
	for _, c := range []struct{ name, folder string }{
		{"legacy name", "Solo.A"}, {"agents is a link", "linked"}, {"agents is a file", "flat"},
		{"session folder is a link", "mirror"}, {"link to a missing folder", "gone"}, {"links to no session", "notes"},
		{"name not valid", "team+a"},
	} {
		t.Run(c.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			base := filepath.Join(t.TempDir(), "mail")
			configureSendTestRoot(t, base)
			session := filepath.Join(base, c.folder)
			switch c.folder {
			case "Solo.A":
				ensureSendSessionAgent(t, session, "builder")
			case "linked":
				if runtime.GOOS == "windows" {
					t.Skip("a symbolic link needs extra rights on Windows")
				}
				if err := os.MkdirAll(session, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(t.TempDir(), filepath.Join(session, "agents")); err != nil {
					t.Fatal(err)
				}
			case "flat":
				if err := os.MkdirAll(session, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(session, "agents"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			case "mirror":
				if runtime.GOOS == "windows" {
					t.Skip("a symbolic link needs extra rights on Windows")
				}
				target := filepath.Join(t.TempDir(), "mirror")
				ensureSendSessionAgent(t, target, "builder")
				if err := os.Symlink(target, session); err != nil {
					t.Fatal(err)
				}
			case "notes":
				if runtime.GOOS == "windows" {
					t.Skip("a symbolic link needs extra rights on Windows")
				}
				file := filepath.Join(t.TempDir(), "notes.md")
				if err := os.WriteFile(file, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				for link, to := range map[string]string{session: file, filepath.Join(base, "empty"): t.TempDir()} {
					if err := os.Symlink(to, link); err != nil {
						t.Fatal(err)
					}
				}
			case "gone":
				if runtime.GOOS == "windows" {
					t.Skip("a symbolic link needs extra rights on Windows")
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "unmounted"), session); err != nil {
					t.Fatal(err)
				}
			case "team+a":
				if err := os.MkdirAll(filepath.Join(session, "agents", "builder"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cov := runOwnerListJSON(t, base).Coverage
			if c.folder == "notes" {
				// A link to a file or to a folder with no agents is no session.
				if !cov.Complete || cov.Roots != 1 || len(cov.Skipped) != 0 {
					t.Fatalf("coverage = %+v", cov)
				}
				return
			}
			if cov.Complete || cov.Roots != 2 || cov.Read != 1 || len(cov.Skipped) != 1 || cov.Skipped[0].Path != session {
				t.Fatalf("coverage = %+v", cov)
			}
		})
	}
}

// ownerListSession makes a base root with one session that holds builder
// and user, and returns the session root.
func ownerListSession(t *testing.T) string {
	t.Helper()
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	payments := filepath.Join(base, "payments")
	ensureSendSessionAgent(t, payments, "builder")
	ensureSendSessionAgent(t, payments, "user")
	return payments
}

// A session folder that cannot be opened is a root not read, not a folder
// that holds no session: the list is incomplete even with nothing in it.
func TestOwnerListCountsASessionFolderItCannotOpen(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions that apply to this user")
	}
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	locked, meta := filepath.Join(base, "locked"), filepath.Join(base, "meta")
	ensureSendSessionAgent(t, locked, "builder")
	// The base's own state folders are never sessions, even when locked.
	for _, dir := range []string{locked, meta} {
		if err := os.Chmod(dir, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	}
	cov := runOwnerListJSON(t, base).Coverage
	if cov.Complete || cov.Roots != 2 || cov.Read != 1 || len(cov.Skipped) != 1 || cov.Skipped[0].Path != locked {
		t.Fatalf("coverage = %+v", cov)
	}
}

// A base folder whose sessions cannot be listed fails the list: the base
// alone is never reported as complete coverage.
func TestOwnerListFailsWhenTheBaseCannotBeListed(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions that apply to this user")
	}
	payments := ownerListSession(t)
	base := filepath.Dir(payments)
	runSendJSONForTest(t, "--root", payments, "--me", "builder", "--to", "user", "--kind", "question", "--body", "Pick one.", "--json")
	// The base's own mailboxes can still be read; its list of sessions cannot.
	if err := os.Chmod(base, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o700) })
	stdout, _, err := captureEnvOutput(t, func() error { return runOwner([]string{"list", "--json", "--root", base}) })
	if err == nil || !strings.Contains(err.Error(), base) || strings.Contains(stdout, `"complete": true`) {
		t.Fatalf("owner list with a base that cannot be listed = %v\n%s", err, stdout)
	}
}

// ownerListProjects makes this project and a peer project that each name the
// other, and returns this project's base root.
func ownerListProjects(t *testing.T) string {
	t.Helper()
	// The board keeps the real path of the base and amq names the base by the
	// path it was given, so the temporary folder must have no symbolic link.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base, peerBase := filepath.Join(dir, "source", ".agent-mail"), filepath.Join(dir, "peer", ".agent-mail")
	configureSendTestRoot(t, base)
	if err := provisionCoopBaseAndSession(peerBase, "payments", []string{"user"}); err != nil {
		t.Fatal(err)
	}
	for _, config := range []struct{ base, project, peer, peerBase string }{{base, "source", "peer", peerBase}, {peerBase, "peer", "source", base}} {
		data, err := json.Marshal(map[string]any{"root": ".agent-mail", "project": config.project, "peers": map[string]string{config.peer: config.peerBase}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(config.base), ".amqrc"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resetAmqrcCache()
	t.Cleanup(resetAmqrcCache)
	return base
}

func runOwnerListJSON(t *testing.T, base string) ownerRequestsResult {
	t.Helper()
	stdout, stderr := captureOutput(t, func() error { return runOwner([]string{"list", "--json", "--root", base}) })
	var result ownerRequestsResult
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("unmarshal: %v\nstdout: %s\nstderr: %s", err, stdout, stderr)
	}
	return result
}

// writeOwnerListQuestion delivers a question from builder to user created at
// created, which amq send cannot set, as amq send writes it: the inbox copy,
// then the outbox copy. edit, when set, changes the header first; the copies
// go to its first recipient and its sender.
func writeOwnerListQuestion(t *testing.T, root, subject string, created time.Time, edit func(*format.Header)) string {
	t.Helper()
	id, err := format.NewMessageID(created)
	if err != nil {
		t.Fatal(err)
	}
	header := format.Header{
		Schema: format.CurrentSchema, ID: id, From: "builder", To: []string{"user"}, Thread: "p2p/builder__user",
		Subject: subject, Created: created.Format(time.RFC3339Nano), Kind: format.KindQuestion, Priority: format.PriorityNormal,
	}
	if edit != nil {
		edit(&header)
	}
	data, err := format.Message{Header: header, Body: "Pick one.\n"}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	delivery := openDeliveryRootForCLITest(t, root)
	if _, err := fsq.DeliverToInbox(delivery, header.To[0], id+".md", data); err != nil {
		t.Fatal(err)
	}
	if _, err := delivery.WriteFileAtomic(fsq.MailboxRootRelativePath(header.From, fsq.MailboxOutboxSent), id+".md", data, 0o600); err != nil {
		t.Fatal(err)
	}
	return id
}

func publishOwnerListPermission(t *testing.T, root string) {
	t.Helper()
	now := time.Now().UTC()
	event, err := permlearn.ParseAtRoot([]byte(`{"hook_event_name":"PermissionRequest","tool_name":"Bash","cwd":"/work/project","tool_input":{"command":"go test"}}`), now, "/work/project")
	if err != nil {
		t.Fatal(err)
	}
	delivery := openDeliveryRootForCLITest(t, root)
	if _, err := permlearn.RecordEvent(delivery, event); err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(delivery, "builder", event, now, filepath.Join(t.TempDir(), "settings.json")); err != nil {
		t.Fatal(err)
	}
}

// breakOwnerListSession makes a session whose inbox cannot be listed: its
// folder is a file.
func breakOwnerListSession(t *testing.T, root string) {
	t.Helper()
	ensureSendSessionAgent(t, root, "builder")
	inbox := fsq.AgentInboxNew(root, "builder")
	if err := os.RemoveAll(inbox); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inbox, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ownerListBoardModel reads the project's mail as the board does, through
// its history source and this build's amq commands, and projects the board.
func ownerListBoardModel(t *testing.T, base string) board.Model {
	t.Helper()
	t.Chdir(filepath.Dir(base))
	identity, err := fsq.StableTreeIdentity(base)
	if err != nil {
		t.Fatal(err)
	}
	store, err := board.NewStore(base, identity, "0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initial, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	env := board.Env{Dir: filepath.Dir(base), Now: time.Now, Run: inProcessAMQRunner{t: t}}
	history, messages, evidence, receipts := boardsource.ReadHistory(t.Context(), env, store.BaseRoot, initial.Pruned, initial.Messages)
	if history.Status != board.StatusOK {
		t.Fatalf("board history = %+v", history)
	}
	acquisition := board.Acquisition{ProjectID: initial.ProjectID, Messages: messages, Evidence: evidence, AnswerReceipts: receipts, Input: board.Input{
		Dir: store.BaseRoot, Now: now, Config: board.DefaultConfig(), Results: []board.NamedResult{{Name: "amq-history", Result: history}},
	}}
	if _, err := store.CommitState(t.Context(), acquisition); err != nil {
		t.Fatal(err)
	}
	state, err := store.ReadView(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return state.Project(board.DefaultConfig(), now, "test")
}

func ownerListBoardFact(item board.OwnerItem, older bool) string {
	replyBy := ""
	if item.ReplyBy != nil {
		replyBy = item.ReplyBy.UTC().Format(time.RFC3339)
	}
	var labels []string
	for _, option := range item.Options {
		labels = append(labels, option.Label)
	}
	notValid := ""
	if strings.HasPrefix(item.NoAnswer, "Its decision block is not valid") {
		notValid = item.NoAnswer
	}
	return ownerListFact(item.Title, item.Kind, item.From, item.Since, replyBy, item.Blocking, item.Door, labels, item.Recommended, notValid, older)
}

func ownerListCLIFact(row ownerRequestRow) string {
	var labels []string
	for _, option := range row.Options {
		labels = append(labels, option.Label)
	}
	return ownerListFact(row.Subject, row.Kind, row.From.Handle+" in "+row.From.Session, row.Since, row.ReplyBy, row.Blocking, row.Door, labels, row.Recommended, row.NotValid, row.Older)
}

func ownerListFact(subject, kind, from string, since time.Time, replyBy string, blocking bool, door string, options []string, recommended, notValid string, older bool) string {
	return fmt.Sprintf("%s | %s | from %s | since %s | reply by %s | blocking %t | door %s | options %s | recommended %s | not valid %s | older %t",
		subject, kind, from, since.UTC().Format(time.RFC3339Nano), replyBy, blocking, door, strings.Join(options, "/"), recommended, notValid, older)
}
