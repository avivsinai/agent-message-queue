package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/followup"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestDispatchRemoteAssignmentRetriesBridgeStartFailure(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("host-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	oldExec, oldLook := execBridgePut, lookAmqBridge
	execBridgePut = func(_, _, _, _ string, _ []byte) error {
		calls++
		return &os.PathError{Op: "fork/exec", Path: "amq-bridge-test", Err: os.ErrPermission}
	}
	lookAmqBridge = func() (string, error) { return "amq-bridge-test", nil }
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })

	args := []string{"assign", "work-prestart", "--me", "lead", "--to", "host-b/builder", "--body", "Build remotely.", "--follow-up", "30m", "--news-within", "20m", "--tracker", "none", "--root", root, "--json"}
	stdout, _, firstErr := captureEnvOutput(t, func() error {
		return dispatchWithTools(args, dispatchTool, syncSharedPR)
	})
	if firstErr == nil {
		t.Fatal("bridge start failure unexpectedly succeeded")
	}
	var first dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &first); err != nil {
		t.Fatalf("first result %q: %v", stdout, err)
	}
	stdout, _, secondErr := captureEnvOutput(t, func() error {
		return dispatchWithTools(args, dispatchTool, syncSharedPR)
	})
	var second dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &second); err != nil {
		t.Fatalf("second result %q: %v", stdout, err)
	}
	if secondErr == nil || calls != 2 {
		t.Fatalf("start failure retry did not invoke the bridge: first=%+v second=%+v secondErr=%v calls=%d", first, second, secondErr, calls)
	}
	if first.Opener != "" || first.BusCommitted || second.Opener != "" || second.BusCommitted {
		t.Fatalf("start failure manufactured a bus opener: first=%+v second=%+v", first, second)
	}
	entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "lead"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("start failure retained outbox entries=%v err=%v", entries, err)
	}
}

func TestDispatchRemoteAssignmentRecoversUncertainAcceptedPut(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("host-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var payloads []format.Message
	oldExec, oldLook := execBridgePut, lookAmqBridge
	execBridgePut = func(_, _, _, _ string, data []byte) error {
		msg, err := format.ParseMessage(data)
		if err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, msg)
		if len(payloads) == 1 {
			return errors.New("bridge retained the payload and then failed")
		}
		return nil
	}
	lookAmqBridge = func() (string, error) { return "amq-bridge-test", nil }
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })

	args := []string{"assign", "work-uncertain", "--me", "lead", "--to", "host-b/builder", "--body", "Build remotely.", "--follow-up", "30m", "--news-within", "20m", "--tracker", "none", "--root", root, "--json"}
	stdout, stderr, firstErr := captureEnvOutput(t, func() error {
		return dispatchWithTools(args, dispatchTool, syncSharedPR)
	})
	if firstErr == nil {
		t.Fatal("accepted-then-error bridge put unexpectedly succeeded")
	}
	var first dispatch.Result
	if err := json.Unmarshal([]byte(stdout), &first); err != nil {
		t.Fatalf("first result %q: %v", stdout, err)
	}
	if first.Opener == "" || !first.BusCommitted {
		t.Fatalf("uncertain retained put did not preserve its bus opener: %+v", first)
	}
	if !strings.Contains(stderr, "amq trace '"+first.Opener+"'") || !strings.Contains(stderr, "amq-bridge status --root '") {
		t.Fatalf("uncertain put omitted inspection commands: %q", stderr)
	}
	retry := dispatchResult(t, root, dispatchTool, "assign", "work-uncertain", "--me", "lead", "--to", "host-b/builder", "--body", "Build remotely.", "--follow-up", "30m", "--news-within", "20m", "--tracker", "none")
	if retry.Opener != first.Opener || len(payloads) != 1 {
		t.Fatalf("retry duplicated the accepted assignment: first=%+v retry=%+v payloads=%d", first, retry, len(payloads))
	}
	entries, err := os.ReadDir(fsq.AgentOutboxSent(root, "lead"))
	if err != nil || len(entries) != 1 || entries[0].Name() != first.Opener+".md" {
		t.Fatalf("retained outbox = %v, err=%v, opener=%s", entries, err, first.Opener)
	}
}

func TestDispatchRemoteAssignmentQueuesRetriesAndFinishes(t *testing.T) {
	root := initializedSendMailboxRoot(t, "lead")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("host-a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var payloads []format.Message
	oldExec, oldLook := execBridgePut, lookAmqBridge
	execBridgePut = func(binary, sourceRoot, destination, sender string, data []byte) error {
		if sourceRoot != root || destination != "host-b/builder" || sender != "lead" {
			t.Fatalf("bridge put: root=%q destination=%q sender=%q", sourceRoot, destination, sender)
		}
		msg, err := format.ParseMessage(data)
		if err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, msg)
		return nil
	}
	bridgeFailure := errors.New("amq-bridge is not on PATH")
	lookAmqBridge = func() (string, error) {
		if bridgeFailure != nil {
			return "", bridgeFailure
		}
		return "amq-bridge-test", nil
	}
	t.Cleanup(func() { execBridgePut, lookAmqBridge = oldExec, oldLook })

	noClockArgs := []string{"assign", "work-remote", "--me", "lead", "--to", "host-b/builder", "--body", "Build remotely.", "--tracker", "none"}
	_, _, noClockErr := captureEnvOutput(t, func() error {
		return dispatchWithTools(append(noClockArgs, "--root", root), dispatchTool, syncSharedPR)
	})
	if noClockErr == nil || !strings.Contains(noClockErr.Error(), "remote assignment requires --follow-up or --news-within") || len(payloads) != 0 {
		t.Fatalf("remote assignment without a clock: err=%v payloads=%d", noClockErr, len(payloads))
	}

	args := []string{"assign", "work-remote", "--me", "lead", "--to", "host-b/builder", "--body", "Build remotely.", "--follow-up", "30m", "--news-within", "20m", "--tracker", "none"}
	failureStdout, failureOutput, failureErr := captureEnvOutput(t, func() error {
		return dispatchWithTools(append(args, "--root", root, "--json"), dispatchTool, syncSharedPR)
	})
	var refused dispatch.Result
	if err := json.Unmarshal([]byte(failureStdout), &refused); err != nil {
		t.Fatalf("refused assignment result %q: %v", failureStdout, err)
	}
	if failureErr == nil || failureOutput != "" || refused.Opener != "" || refused.BusCommitted || len(payloads) != 0 {
		t.Fatalf("definitely refused assignment: err=%v result=%+v output=%q payloads=%d", failureErr, refused, failureOutput, len(payloads))
	}
	bridgeFailure = nil

	assigned := dispatchResult(t, root, dispatchTool, args...)
	if !assigned.Routed || assigned.Opener == "" || len(payloads) != 1 {
		t.Fatalf("remote assignment = %+v, payloads=%d", assigned, len(payloads))
	}
	opener := payloads[0]
	scan, err := thread.CollectAll([]thread.ScanRoot{{Root: root}}, time.Time{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	projection := thread.ReduceObligations([]thread.ScanRoot{{Root: root}}, scan.Entries, time.Time{}, nil)
	if len(projection.Obligations) != 0 || len(projection.OutboundOpeners) != 1 || projection.OutboundOpeners[0].Closed || len(projection.RoutedObligations) != 1 || projection.RoutedObligations[0].Owner.Handle != "host-b/builder" {
		t.Fatalf("remote assignment projection = %+v, routed=%+v", projection.Obligations, projection.OutboundOpeners)
	}
	if opener.Header.ID != assigned.Opener || opener.Header.Kind != format.KindTodo || opener.Header.Context[format.TaskRefKey] != "work-remote" || !slices.Equal(opener.Header.To, []string{"host-b/builder"}) {
		t.Fatalf("queued opener = %+v", opener.Header)
	}
	clockSnapshot := func() map[string][]byte {
		t.Helper()
		entries, err := os.ReadDir(fsq.AgentFollowUps(root, "lead"))
		if err != nil {
			t.Fatal(err)
		}
		clocks := make(map[string][]byte, len(entries))
		for _, entry := range entries {
			data, err := os.ReadFile(filepath.Join(fsq.AgentFollowUps(root, "lead"), entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			clocks[entry.Name()] = data
		}
		return clocks
	}
	originalClocks := clockSnapshot()
	if len(originalClocks) != 2 {
		t.Fatalf("armed clocks = %v, want completion and news", originalClocks)
	}
	retry := dispatchResult(t, root, dispatchTool, noClockArgs...)
	if retry.Opener != assigned.Opener || len(payloads) != 1 {
		t.Fatalf("retry duplicated remote assignment: %+v payloads=%d", retry, len(payloads))
	}
	for name, before := range originalClocks {
		if after := clockSnapshot()[name]; !bytes.Equal(before, after) {
			t.Fatalf("retry rewrote existing clock %s", name)
		}
	}
	completionName := assigned.Opener + ".json"
	if err := os.Remove(filepath.Join(fsq.AgentFollowUps(root, "lead"), completionName)); err != nil {
		t.Fatal(err)
	}
	repaired := dispatchResult(t, root, dispatchTool, args...)
	if repaired.Opener != assigned.Opener || len(payloads) != 1 {
		t.Fatalf("clock repair duplicated assignment: %+v payloads=%d", repaired, len(payloads))
	}
	afterRepair := clockSnapshot()
	restored := afterRepair[completionName]
	var oldCompletion, newCompletion followup.Timer
	if err := json.Unmarshal(originalClocks[completionName], &oldCompletion); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(restored, &newCompletion); err != nil {
		t.Fatal(err)
	}
	created, err := time.Parse(time.RFC3339Nano, opener.Header.Created)
	if err != nil {
		t.Fatal(err)
	}
	if !newCompletion.Due.Equal(oldCompletion.Due) || !newCompletion.Sent.Equal(created) {
		t.Fatalf("restored completion = %+v, original due=%s opener=%s", newCompletion, oldCompletion.Due, opener.Header.Created)
	}
	newsName := assigned.Opener + ".news"
	if !bytes.Equal(clockSnapshot()[newsName], originalClocks[newsName]) {
		t.Fatal("clock repair rewrote the existing news timer")
	}
	stdout, _, err := captureEnvOutput(t, func() error {
		return dispatchWithTools(append(args, "--root", root), dispatchTool, syncSharedPR)
	})
	if err != nil || !strings.Contains(stdout, "queued for host-b/builder") || !strings.Contains(stdout, "queued is not a delivery receipt") || strings.Contains(stdout, "assigned to") {
		t.Fatalf("remote report = %q, err=%v", stdout, err)
	}

	landOut, _, landErr := captureEnvOutput(t, func() error {
		return dispatchWithTools([]string{"land", "work-remote", "--me", "lead", "--pr", "7", "--head", "1111111111111111111111111111111111111111", "--tracker", "none", "--root", root}, dispatchTool, syncSharedPR)
	})
	if landErr == nil || !strings.Contains(landErr.Error(), "land is not supported for a remote host assignment") || len(payloads) != 1 {
		t.Fatalf("remote land = %q, err=%v, payloads=%d", landOut, landErr, len(payloads))
	}

	const commit = "1111111111111111111111111111111111111111"
	run := func(argv []string) ([]byte, error) {
		switch {
		case argv[0] == "git":
			return []byte("https://github.com/example/project.git"), nil
		case argv[0] == "gh" && slices.Contains(argv, "list"):
			return []byte(`[{"number":7,"body":"Bead: work-remote"}]`), nil
		case argv[0] == "gh" && slices.Contains(argv, "view"):
			return []byte(fmt.Sprintf(`{"number":7,"state":"MERGED","body":"Bead: work-remote","mergeCommit":{"oid":%q},"mergedAt":%q}`, commit, time.Now().UTC().Format(time.RFC3339))), nil
		default:
			return nil, fmt.Errorf("unexpected command %v", argv)
		}
	}
	finishArgs := []string{"finish", "work-remote", "--me", "lead", "--pr", "7", "--tracker", "none"}
	finished := dispatchResult(t, root, run, finishArgs...)
	if !finished.Routed || !finished.BusClosed || finished.Opener != assigned.Opener || len(payloads) != 2 {
		t.Fatalf("remote finish = %+v, payloads=%d", finished, len(payloads))
	}
	settlement := payloads[1]
	if settlement.Header.ID != finished.Settlement || settlement.Header.Kind != format.KindDecision || !slices.Contains(settlement.Header.Labels, "done") || !slices.Equal(settlement.Header.Refs, []string{assigned.Opener}) || !slices.Equal(settlement.Header.To, []string{"host-b/builder"}) {
		t.Fatalf("queued settlement = %+v", settlement.Header)
	}
	replayed := dispatchResult(t, root, run, finishArgs...)
	if replayed.Settlement != finished.Settlement || !replayed.BusCommitted || len(payloads) != 2 {
		t.Fatalf("finish retry duplicated settlement: %+v payloads=%d", replayed, len(payloads))
	}
}
