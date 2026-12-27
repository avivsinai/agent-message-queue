package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// mineQueue is a session queue under a numbered base where the owner enabled
// capture for two seats, each seat typed one prompt, and the owner sent the
// lead one message.
type mineQueue struct {
	base, root                            string
	leadID, peerID, leadAlias, ownerMsgID string
}

const (
	mineLeadWords  = "Ship the release notes today.\nKeep the exact words."
	minePeerWords  = "Peer seat words that the lead must not see."
	mineOwnerWords = "An owner message is not a capture."
)

func newMineQueue(t *testing.T) mineQueue {
	t.Helper()
	setOptionalEnv(t, envMe, "", false) // The owner configures from an unpinned owner terminal.
	clearInstructionAgentMarkers(t)
	q := mineQueue{base: filepath.Join(t.TempDir(), ".agent-mail")} // the default co-op layout
	q.root = filepath.Join(q.base, "team")
	if err := fsq.EnsureRootDirs(q.base); err != nil {
		t.Fatal(err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runInit([]string{"--root", q.root, "--agents", "lead,peer"})
	}); err != nil {
		t.Fatalf("init the session queue: %v", err)
	}
	if _, stderr, err := runDisplayInstruction(t, "start-numbering", "--root", q.base, "--json"); err != nil {
		t.Fatalf("start-numbering: %v, stderr = %q", err, stderr)
	}
	delivery, err := fsq.SnapshotDeliveryRoot(q.root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(q.root, delivery)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	observed := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	for i, seat := range []struct{ handle, words string }{{"lead", mineLeadWords}, {"peer", minePeerWords}} {
		if _, stderr, err := runDisplayInstruction(t, "configure", "--root", q.root, "--seat", seat.handle, "--harness", "claude",
			"--native-session", "sess-"+seat.handle, "--target-id", "cc-"+seat.handle, "--instance", "inst-"+seat.handle, "--enable", "--json"); err != nil {
			t.Fatalf("configure %s: %v, stderr = %q", seat.handle, err, stderr)
		}
		at := observed.Add(time.Duration(i) * time.Second)
		id := fmt.Sprintf("%s_pid123_abcd123%d", at.Format(fsq.IDStampLayout), i)
		captured, err := instruction.CaptureTerminal(pinned, instruction.TerminalInput{Harness: "claude", Seat: seat.handle,
			NativeSession: "sess-" + seat.handle, TargetID: "cc-" + seat.handle, Instance: "inst-" + seat.handle, EventID: id,
			Interactive: true, Words: seat.words, ObservedAt: at})
		if err != nil || !captured.Captured {
			t.Fatalf("capture %s = %#v, %v", seat.handle, captured, err)
		}
		if seat.handle == "lead" {
			q.leadID = id
		} else {
			q.peerID = id
		}
	}
	index, err := displayid.Load(openDeliveryRootForCLITest(t, q.base))
	if err != nil {
		t.Fatal(err)
	}
	alias, found := index.Lookup(displayid.KindOwnerRecord, displayid.Target{Root: "session/" + filepath.Base(q.root), ID: q.leadID})
	if !found {
		t.Fatalf("the capture of lead has no display alias")
	}
	q.leadAlias = alias
	q.ownerMsgID, _ = runSendJSONForTest(t, "--root", q.root, "--me", thread.HumanHandle, "--to", "lead", "--kind", "todo",
		"--body", mineOwnerWords, "--json")["id"].(string)
	if q.ownerMsgID == "" {
		t.Fatal("owner message to lead has no ID")
	}
	return q
}

// pinSeat runs the rest of the test as a seat that co-op exec pinned to the
// session queue.
func (q mineQueue) pinSeat(t *testing.T, handle string) {
	t.Helper()
	for _, pair := range buildCoopExecEnvironment(nil, q.root, handle, filepath.Base(q.root)) {
		key, value, _ := strings.Cut(pair, "=")
		t.Setenv(key, value)
	}
}

type mineList struct {
	Records []struct {
		instruction.Projection
		Verification instruction.Verification `json:"verification"`
	} `json:"records"`
	Unattributed int    `json:"unattributed"`
	Permission   string `json:"permission_to_execute"`
}

func runInstructionOutput(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var result error
	stdout, _ := captureOutput(t, func() error {
		result = runInstruction(args)
		return nil
	})
	return stdout, result
}

func listMine(t *testing.T, args ...string) (mineList, string, error) {
	t.Helper()
	stdout, err := runInstructionOutput(t, append([]string{"list", "--mine", "--json"}, args...)...)
	var out mineList
	if err == nil {
		if decodeErr := json.Unmarshal([]byte(stdout), &out); decodeErr != nil {
			t.Fatalf("list --mine output %q: %v", stdout, decodeErr)
		}
	}
	return out, stdout, err
}

// A seat finds its own captured words with their alias, promotes them by that
// ID, and sees the new lifecycle; another seat's capture never appears.
func TestInstructionListMineFindsAndPromotesOwnCapture(t *testing.T) {
	q := newMineQueue(t)
	q.pinSeat(t, "lead")

	list, stdout, err := listMine(t)
	if err != nil || len(list.Records) != 1 || list.Unattributed != 0 {
		t.Fatalf("list --mine = %q, %v", stdout, err)
	}
	// Review finding: PR #3008 review: the --mine object had no
	// permission_to_execute, which the owner-instructions JSON always returns.
	if list.Permission != "not_granted" {
		t.Fatalf("list --mine permission_to_execute = %q, want not_granted", list.Permission)
	}
	row := list.Records[0]
	if row.Record.MessageID != q.leadID || row.Record.Words != mineLeadWords || row.Record.Capture.Source.Seat != "lead" ||
		row.Record.DisplayNumber != q.leadAlias || row.Lifecycle.State == "" || row.Lifecycle.PromotionID != "" ||
		!row.Verification.OwnerVerified || row.Verification.State != "verified_terminal" {
		t.Fatalf("own capture row = %#v", row)
	}
	for _, hidden := range []string{q.peerID, minePeerWords, q.ownerMsgID, mineOwnerWords} {
		if strings.Contains(stdout, hidden) {
			t.Fatalf("list --mine shows %q, which is not a capture of this seat: %s", hidden, stdout)
		}
	}

	if _, _, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promote", row.Record.MessageID, "--json"})
	}); err != nil {
		t.Fatalf("promote the listed capture: %v", err)
	}
	list, stdout, err = listMine(t)
	if err != nil || len(list.Records) != 1 || list.Records[0].Lifecycle.PromotionID == "" || list.Records[0].Lifecycle.PromotedBy != "lead" {
		t.Fatalf("list --mine after promote = %q, %v", stdout, err)
	}
}

// Review finding: PR #3008 review: a listed capture that promote refuses, such
// as one captured under the physical path of a queue that the seat reaches
// through a symlink, said only "unpromoted". The row must say why promote
// refuses it.
func TestInstructionListMineShowsWhyPromoteRefusesACapture(t *testing.T) {
	q := newMineQueue(t)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(q.base), link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	q.root = filepath.Join(link, filepath.Base(q.base), filepath.Base(q.root))
	q.pinSeat(t, "lead")

	list, stdout, err := listMine(t)
	if err != nil || len(list.Records) != 1 {
		t.Fatalf("list --mine through a symlink = %q, %v", stdout, err)
	}
	if v := list.Records[0].Verification; v.OwnerVerified || v.State != "invalid_provenance" ||
		v.Reason != "source root does not match the instruction namespace" {
		t.Fatalf("verification of a capture that promote refuses = %#v", v)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runInstruction([]string{"promote", q.leadID, "--json"})
	}); err == nil || !strings.Contains(err.Error(), "invalid or divergent promotion") {
		t.Fatalf("promote of a capture whose source root does not match = %v", err)
	}
}

// Identity comes only from a verified agent seat pin: a flag cannot read
// another seat or queue, a bad pin is refused, and the seat pin does not open
// the owner's full list.
func TestInstructionListMineTakesIdentityOnlyFromThePin(t *testing.T) {
	q := newMineQueue(t)
	q.pinSeat(t, "lead")
	// Review finding: PR #3008 review: --strict was accepted and did nothing, and
	// --include-deviations failed with a message about --state open.
	for _, args := range [][]string{{"--me", "peer"}, {"--root", q.base}, {"--session", "team"}, {"--state", "open"},
		{"--ignore-session-pin"}, {"--include-deviations"}, {"--strict"}} {
		_, stdout, err := listMine(t, args...)
		if err == nil || GetExitCode(err) != ExitUsage || stdout != "" || !strings.Contains(err.Error(), "takes no "+args[0]) {
			t.Fatalf("list --mine %v = %q, %v", args, stdout, err)
		}
	}
	if stdout, err := runInstructionOutput(t, "list", "--json"); err == nil || stdout != "" {
		t.Fatalf("a seat pin opened the owner's full list: %q, %v", stdout, err)
	}
	for _, bad := range []struct {
		name, want string
		pin        func(t *testing.T)
	}{
		{"owner handle", "requires a pinned agent seat", func(t *testing.T) { q.pinSeat(t, thread.HumanHandle) }},
		{"no pin", "requires a pinned queue and base", func(t *testing.T) {
			for _, key := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession, envMe} {
				setOptionalEnv(t, key, "", false)
			}
		}},
		{"session not of the queue", "is not", func(t *testing.T) { t.Setenv(envSession, "other") }},
	} {
		t.Run(bad.name, func(t *testing.T) {
			bad.pin(t)
			if _, stdout, err := listMine(t); err == nil || GetExitCode(err) != ExitContextMismatch || stdout != "" ||
				!strings.Contains(err.Error(), bad.want) {
				t.Fatalf("list --mine = %q, %v", stdout, err)
			}
		})
	}
}

// A record that names no seat cannot be tied to one. It is counted, its ID
// and words stay hidden, and the seat's own capture still lists.
func TestInstructionListMineCountsARecordWithNoSeat(t *testing.T) {
	for _, edit := range []struct{ name, from, to string }{
		{"capture of a newer unknown type", `"type": "terminal_prompt"`, `"type": "terminal_prompt_v9"`},
		// Review finding: PR #3008 review: a readable capture with an empty
		// source.seat was neither listed nor counted. A seat that is not a
		// valid agent handle names no seat either.
		{"readable capture with an empty seat", `"seat": "peer"`, `"seat": ""`},
		{"readable capture with an uppercase seat", `"seat": "peer"`, `"seat": "Lead"`},
		{"readable capture with an invalid seat", `"seat": "peer"`, `"seat": "no such seat!"`},
		{"readable capture with the owner seat", `"seat": "peer"`, `"seat": "` + thread.HumanHandle + `"`},
	} {
		t.Run(edit.name, func(t *testing.T) {
			q := newMineQueue(t)
			path := filepath.Join(fsq.AgentOutboxSent(q.root, thread.HumanHandle), q.peerID+".md")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(data), edit.from) != 1 {
				t.Fatalf("%s not found once in %s", edit.from, data)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(data), edit.from, edit.to, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			q.pinSeat(t, "lead")
			list, stdout, err := listMine(t)
			if err != nil || list.Unattributed != 1 || len(list.Records) != 1 || list.Records[0].Record.MessageID != q.leadID ||
				strings.Contains(stdout, q.peerID) || strings.Contains(stdout, minePeerWords) {
				t.Fatalf("list --mine with a record that names no seat = %q, %v", stdout, err)
			}
		})
	}
}

// When the owner history cannot be scanned, no record can be tied to a seat,
// so the whole list refuses and prints nothing.
func TestInstructionListMineRefusesAnUnreadableHistory(t *testing.T) {
	q := newMineQueue(t)
	path := filepath.Join(fsq.AgentOutboxSent(q.root, thread.HumanHandle), "2026-01-02T03-04-09.000Z_pid123_abcd1239.md")
	if err := os.WriteFile(path, []byte("no header\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	q.pinSeat(t, "lead")
	if _, stdout, err := listMine(t); err == nil || GetExitCode(err) != ExitActionRequired || stdout != "" {
		t.Fatalf("list --mine with an unreadable history = %q, %v", stdout, err)
	}
}
