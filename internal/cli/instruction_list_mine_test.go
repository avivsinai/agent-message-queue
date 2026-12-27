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
// capture for two seats and each seat typed one prompt.
type mineQueue struct {
	base, root                string
	leadID, peerID, leadAlias string
}

const (
	mineLeadWords = "Ship the release notes today.\nKeep the exact words."
	minePeerWords = "Peer seat words that the lead must not see."
)

func newMineQueue(t *testing.T) mineQueue {
	t.Helper()
	setOptionalEnv(t, envMe, "", false) // The owner configures from an unpinned owner terminal.
	clearInstructionAgentMarkers(t)
	q := mineQueue{base: filepath.Join(t.TempDir(), ".agent-mail")} // the default co-op layout
	q.root = filepath.Join(q.base, "team")
	for _, root := range []string{q.base, q.root} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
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
		// The capture endpoint numbers each saved capture the same way.
		alias, err := displayid.AllocateRecord(pinned, displayid.KindOwnerRecord, id)
		if err != nil {
			t.Fatal(err)
		}
		if seat.handle == "lead" {
			q.leadID, q.leadAlias = id, alias
		} else {
			q.peerID = id
		}
	}
	return q
}

// pinSeat runs the rest of the test as a seat pinned to the session queue.
func (q mineQueue) pinSeat(t *testing.T, handle string) {
	t.Helper()
	rootID, baseID := treeIdentityTokens(q.root, q.base)
	t.Setenv(envRoot, q.root)
	t.Setenv(envBaseRoot, q.base)
	t.Setenv(envRootID, rootID)
	t.Setenv(envBaseRootID, baseID)
	t.Setenv(envSession, filepath.Base(q.root))
	t.Setenv(envMe, handle)
}

type mineList struct {
	Records      []instruction.Projection `json:"records"`
	Unattributed int                      `json:"unattributed"`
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
	row := list.Records[0]
	if row.Record.MessageID != q.leadID || row.Record.Words != mineLeadWords || row.Record.Capture.Source.Seat != "lead" ||
		row.Record.DisplayNumber != q.leadAlias || row.Lifecycle.State == "" || row.Lifecycle.PromotionID != "" {
		t.Fatalf("own capture row = %#v", row)
	}
	if strings.Contains(stdout, q.peerID) || strings.Contains(stdout, minePeerWords) {
		t.Fatalf("list --mine shows another seat's capture: %s", stdout)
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

// Identity comes only from the pin: a flag cannot read another seat or queue,
// the owner pin and an unpinned shell are refused, and the seat pin does not
// open the owner's full list.
func TestInstructionListMineTakesIdentityOnlyFromThePin(t *testing.T) {
	q := newMineQueue(t)
	q.pinSeat(t, "lead")
	for _, args := range [][]string{{"--me", "peer"}, {"--root", q.base}, {"--session", "team"}} {
		_, stdout, err := listMine(t, args...)
		if err == nil || GetExitCode(err) != ExitUsage || stdout != "" {
			t.Fatalf("list --mine %v = %q, %v", args, stdout, err)
		}
	}
	if stdout, err := runInstructionOutput(t, "list", "--json"); err == nil || stdout != "" {
		t.Fatalf("a seat pin opened the owner's full list: %q, %v", stdout, err)
	}
	t.Setenv(envMe, thread.HumanHandle)
	if _, stdout, err := listMine(t); err == nil || GetExitCode(err) != ExitContextMismatch || stdout != "" ||
		!strings.Contains(err.Error(), "requires a pinned agent seat") {
		t.Fatalf("list --mine under the owner pin = %q, %v", stdout, err)
	}
	t.Setenv(envMe, "lead")
	t.Setenv(envRoot, "")
	if _, stdout, err := listMine(t); err == nil || GetExitCode(err) != ExitContextMismatch || stdout != "" ||
		!strings.Contains(err.Error(), "requires a pinned queue and base") {
		t.Fatalf("list --mine without a pin = %q, %v", stdout, err)
	}
}

// A capture of a newer, unknown type cannot be read or tied to a seat. It is
// counted, never dropped silently, and its ID and words stay hidden, while the
// seat's own capture still lists.
func TestInstructionListMineCountsAnUnreadableRecord(t *testing.T) {
	q := newMineQueue(t)
	path := filepath.Join(fsq.AgentOutboxSent(q.root, thread.HumanHandle), q.peerID+".md")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	broken := strings.Replace(string(data), `"type": "terminal_prompt"`, `"type": "terminal_prompt_v9"`, 1)
	if broken == string(data) {
		t.Fatalf("capture type not found in %s", data)
	}
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	q.pinSeat(t, "lead")
	list, stdout, err := listMine(t)
	if err != nil || list.Unattributed != 1 || len(list.Records) != 1 || list.Records[0].Record.MessageID != q.leadID ||
		strings.Contains(stdout, q.peerID) || strings.Contains(stdout, minePeerWords) {
		t.Fatalf("list --mine with an unreadable record = %q, %v", stdout, err)
	}
}
