package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func runTeamCaptured(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out bytes.Buffer
	_, stderr = captureTestOutput(t, func() { code = runTeam(args, strings.NewReader(""), &out) })
	return code, out.String(), stderr
}

// The owner check refused every team new call from an agent session, so an
// agent could not see the preview of a team it proposes. Now a coder pinned to
// the session ops, as amq env pins it, gets the preview without the trust
// token. It changes no file, and every amq child of the board read is marked
// as a managed session, so a child that would write refuses.
func TestTeamNewAgentPreviewHasNoTokenAndWritesNothing(t *testing.T) {
	checkTeamNewAgentPreview(t, false)
}

// A coop seat runs with AMQ_MANAGED_SESSION=1 and both identity pins, as coop
// exec sets them; its preview works and writes nothing.
func TestTeamNewAgentPreviewFromACoopSeat(t *testing.T) {
	checkTeamNewAgentPreview(t, true)
}

func checkTeamNewAgentPreview(t *testing.T, coopSeat bool) {
	t.Helper()
	fixture := newTeamNewCommandFixture(t, "claude", "codex")
	// The board is made again with this computer's host identity, as
	// amq-board sync --init makes it, because the preview reads the real board.
	host, err := boardHostID(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(fixture.store.Dir); err != nil {
		t.Fatal(err)
	}
	if fixture.store, err = board.NewStore(fixture.base, fixture.store.BaseRootID, host); err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	initialized, err := fixture.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.store.Commit(t.Context(), board.Acquisition{ProjectID: initialized.ProjectID, Input: fixture.state.Input}); err != nil {
		t.Fatal(err)
	}
	seat := filepath.Join(fixture.base, "ops")
	if err := fsq.EnsureRootDirs(seat); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", seat)
	t.Setenv("AM_BASE_ROOT", fixture.base)
	t.Setenv("AM_SESSION", "ops")
	t.Setenv("AM_ME", "coder")
	// amq env and coop exec also pin both tree identities.
	for name, path := range map[string]string{"AM_ROOT_ID": seat, "AM_BASE_ROOT_ID": fixture.base} {
		id, err := fsq.StableTreeIdentity(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(name, id)
	}
	if coopSeat {
		t.Setenv(sessionguard.ManagedSessionEnv, "1")
	}
	folder := filepath.Dir(fixture.base)
	t.Chdir(folder)
	if ownerproof.GuardWrite(seat, "user") == nil {
		t.Fatal("the coder seat passed the owner check")
	}
	// Review finding: PR 3046 review found that a successful agent preview
	// started with "owner proof refused", which reads like a failure. It now
	// says that it is an agent preview and names the folder for the owner.
	notice := "Agent preview: no trust token. To create this team, the owner runs in '" + folder + "': "
	calls := teamTestEvidence("calls.ndjson")
	if err := os.Remove(calls); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	trees := func() []string {
		return []string{teamNewTestTree(t, fixture.base), teamNewTestTree(t, fixture.project), teamNewTestTree(t, os.Getenv("HOME"))}
	}
	before := trees()

	// The value of --repo is a separate word, the normal spelling. A newline
	// and a tab stay allowed in a value: inside the quotes they cannot run a
	// command.
	code, stdout, stderr := runTeamCaptured(t, "new", "--dry-run", "--repo", "alpha", "--name=alpha", "--mission=Read the code.\n\tThen report.")
	if code != 0 || !strings.Contains(stdout, "Team: alpha\n") || !strings.Contains(stdout, "\n"+notice+"amq team new '--mission=Read the code.\n\tThen report.' --name=alpha --repo=alpha\n") ||
		strings.Contains(stdout, "Trust token:") || !strings.Contains(stdout, "Dry run: no team action was reserved") || !strings.Contains(stdout, "\nAgent session: ") {
		t.Fatalf("agent dry run: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}

	code, stdout, stderr = runTeamCaptured(t, "new", "--plan", "--repo=alpha")
	if code != 0 || stderr != notice+"amq team new --repo=alpha\n" {
		t.Fatalf("agent plan: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var fields map[string]json.RawMessage
	var preview teamNewPreview
	if json.Unmarshal([]byte(stdout), &fields) != nil || json.Unmarshal([]byte(stdout), &preview) != nil {
		t.Fatalf("agent plan JSON: %s", stdout)
	}
	if _, found := fields["trust_token"]; found || string(fields["preview_context"]) != `"agent_session"` ||
		len(preview.Seats) != 2 || !strings.HasPrefix(preview.PlanDigest, "sha256:") {
		t.Fatalf("agent plan = %s", stdout)
	}

	if after := trees(); !slices.Equal(before, after) {
		t.Fatalf("agent preview wrote files\nbefore=%v\nafter=%v", before, after)
	}
	if coopSeat {
		return // every amq child inherits the marker from the seat
	}
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	children := 0
	for scanner := bufio.NewScanner(bytes.NewReader(raw)); scanner.Scan(); {
		var call struct {
			Argv    []string `json:"argv"`
			Managed string   `json:"managed_session"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &call); err != nil {
			t.Fatal(err)
		}
		// The version probe runs before the board is read, with the process
		// environment; it writes nothing.
		if slices.Equal(call.Argv, []string{"--version"}) {
			continue
		}
		children++
		if call.Managed != "1" {
			t.Fatalf("amq child without the managed-session marker: %v", call.Argv)
		}
	}
	if children == 0 {
		t.Fatalf("no amq child was logged: %s", raw)
	}
}

// An agent session may run only a plain team new preview. Every other call,
// and every team defaults call, keeps the owner refusal, byte for byte,
// before any file access.
func TestTeamAgentRefusesEveryOtherCall(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_ME", "coder")
	refusal := ownerproof.GuardWrite("", "user")
	if refusal == nil {
		t.Fatal("the coder seat passed the owner check")
	}
	token := "sha256:" + strings.Repeat("1", 64)
	for _, args := range [][]string{
		{"new"},
		{"new", "--repo=alpha"},
		{"new", "--yes", "--trust", token},
		{"new", "-yes", "--dry-run"},
		{"new", "--dry-run", "--yes", "--trust", token},
		{"new", "--plan", "--trust=" + token},
		// One repository path is a plain preview; a second word is not.
		{"new", "--dry-run", "--", "--yes", "stray"},
		{"new", "--dry-run", "stray", "words"},
		{"new", "--dry-run", "--repo=alpha", "stray"},
		{"new", "--action-id", "A-01234567-0123456789ab", "--dry-run"},
		{"new", "--choice", "a=b", "--dry-run"},
		{"new", "--mission", "-", "--dry-run"},
		{"new", "-mission", "-", "--dry-run"},
		{"new", "--mission=-", "--dry-run"},
		{"new", "-mission=-", "--dry-run"},
		{"new", "--dry-run=false"},
		// amq passes this call on, as a bare --dry-run is among the words,
		// but here it is the value of --mission, so it is no preview.
		{"new", "--mission", "--dry-run"},
		{"new", "--help"},
		{"new", "--dry-run", "--help"},
		{"new", "--dry-run", "--bogus"},
		{"defaults", "--reset"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			code, stdout, stderr := runTeamCaptured(t, args...)
			if code != 5 || stdout != "" || stderr != "amq-board: "+refusal.Error()+"\n" {
				t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
			}
			if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
				t.Fatalf("agent call accessed HOME: entries=%v err=%v", entries, err)
			}
		})
	}
}

// Review finding: PR 3046 review found that an agent value reached the
// command printed for the owner with its control characters: Ctrl-U and CR in
// --mission cleared the pasted line and ran a second command, also inside a
// bracketed paste, and the same happened with --repo. Any set value or folder
// name with a control character other than newline and tab is now refused
// before the notice, and no owner command is printed.
func TestTeamNewAgentPreviewRefusesControlCharacters(t *testing.T) {
	clearTeamOwnerEnvironment(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_ME", "coder")
	if ownerproof.GuardWrite("", "user") == nil {
		t.Fatal("the coder seat passed the owner check")
	}
	refused := func(t *testing.T, what string, args ...string) {
		t.Helper()
		code, stdout, stderr := runTeamCaptured(t, append([]string{"new", "--dry-run"}, args...)...)
		if want := "amq-board: " + what + " has a control character or invalid UTF-8, which the owner's command cannot carry\n"; code != exitUsage || stdout != "" || stderr != want {
			t.Fatalf("exit %d\nstdout:\n%q\nstderr:\n%q\nwant:\n%q", code, stdout, stderr, want)
		}
		if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
			t.Fatalf("refused call accessed HOME: entries=%v err=%v", entries, err)
		}
	}
	for _, test := range []struct {
		class, what string
		args        []string
	}{
		{"ESC, the end of a bracketed paste", "--mission", []string{"--mission=ok\x1b[201~touch PWNED"}},
		{"CR", "--mission", []string{"--mission=ok\rtouch PWNED"}},
		{"NUL, which an exec argument cannot carry", "--mission", []string{"--mission=ok\x00"}},
		{"backspace", "--mission", []string{"--mission=ok\b"}},
		{"Ctrl-U", "--mission", []string{"--mission=ok\x15touch PWNED\r"}},
		{"DEL", "--name", []string{"--name=be\x7fta"}},
		{"C1", "--mission", []string{"--mission=ok\u009b2J"}},
		// The words stay quoted, but the shown command differs from the real one.
		{"a bidi control", "--mission", []string{"--mission=ok\u202e"}},
		{"a raw C1 byte, invalid UTF-8", "--mission", []string{"--mission=ok\x9b2J"}},
		{"in --repo", "--repo", []string{"--repo=alpha\x15"}},
		{"in a later repeated value", "--consultant", []string{"--consultant=codex:gpt-5.5", "--consultant=pi:x\x1b"}},
	} {
		t.Run(test.class, func(t *testing.T) { refused(t, test.what, test.args...) })
	}
	t.Run("in the folder name", func(t *testing.T) {
		folder := filepath.Join(t.TempDir(), "team\x1b[201~x")
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		t.Chdir(folder)
		refused(t, "the current folder", "--repo=alpha")
	})
}
