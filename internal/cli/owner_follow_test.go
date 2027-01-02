package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func openSubjectPromises(base, me string) ([]thread.Follow, error) {
	found := ownerask.Open([]thread.ScanRoot{{Root: base, Agents: []string{me, "user"}}}, time.Time{}, nil)
	promises := make([]thread.Follow, 0)
	for _, follow := range found.Follows {
		object, _ := follow.Record.Context["follow"].(map[string]any)
		subject, _ := object["subject"].(string)
		if follow.Record.From == me && strings.TrimSpace(subject) != "" && follow.State != thread.FollowResult && follow.State != thread.FollowEnded {
			promises = append(promises, follow)
		}
	}
	return promises, nil
}

func TestOwnerFollowCommandResultAndEnd(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	ensureSendSessionAgent(t, base, "builder")
	ensureSendSessionAgent(t, base, "user")
	request := runSendJSONForTest(t, "--root", base, "--me", "builder", "--to", "user", "--kind", "question", "--subject", "Deploy?", "--body", "Choose", "--json")
	requestID := request["id"].(string)

	first := runOwnerFollowJSON(t, "follow", "--root", base, "--me", "builder", "--json", requestID)
	second := runOwnerFollowJSON(t, "follow", "--root", base, "--me", "builder", "--json", requestID)
	followID := first["id"].(string)
	if second["record"].(map[string]any)["id"] != followID {
		t.Fatalf("second follow wrote or named another record: %+v", second)
	}
	rows := runOwnerFollowListJSON(t, base, "builder")
	if len(rows) != 1 || rows[0].RequestSubject != "Deploy?" || strings.TrimSpace(rows[0].RequestBody) != "Choose" || rows[0].RequestAgent != "user" {
		t.Fatalf("request snapshot = %+v", rows)
	}
	answer := runSendJSONForTest(t, "--root", base, "--me", "user", "--to", "builder", "--kind", "answer", "--refs", requestID, "--body", "Keep it", "--json")
	rows = runOwnerFollowListJSON(t, base, "builder")
	if len(rows) != 1 || rows[0].State != thread.FollowResult || rows[0].Result == nil || rows[0].Result.ID != answer["id"] {
		t.Fatalf("follows = %+v", rows)
	}
	if err := runOwnerUnfollow([]string{"--root", base, "--me", "builder", followID}); GetExitCode(err) != ExitUsage {
		t.Fatalf("agent end error = %v, want usage refusal", err)
	}
	runOwnerFollowJSON(t, "unfollow", "--root", base, "--me", "user", "--json", followID)
	rows = runOwnerFollowListJSON(t, base, "user")
	if len(rows) != 1 || rows[0].State != thread.FollowEnded || rows[0].End == nil || rows[0].End.Context["follow"].(map[string]any)["result"] != answer["id"] {
		t.Fatalf("ended follows = %+v", rows)
	}
	before := cleanupMessageCount(base)
	runOwnerFollowJSON(t, "unfollow", "--root", base, "--me", "user", "--json", followID)
	if after := cleanupMessageCount(base); after != before {
		t.Fatalf("repeat Got it wrote a record: before %d, after %d", before, after)
	}
}

func TestThreadOpenProjectsFollowsFromItsOwnerScan(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	ensureSendSessionAgent(t, base, "builder")
	ensureSendSessionAgent(t, base, "user")
	created := runOwnerFollowJSON(t, "follow", "--root", base, "--me", "builder", "--subject", "Ship the thread-open read", "--json")
	followID := created["id"].(string)
	answer := runSendJSONForTest(t, "--root", base, "--me", "builder", "--to", "user", "--kind", "answer", "--labels", "done", "--thread", created["thread"].(string), "--refs", followID, "--body", "Read complete", "--json")
	text, _, err := captureEnvOutput(t, func() error {
		return runThreadOpen([]string{"--root", base, "--all-sessions", "--include-base", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var result threadOpenResult
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	if !result.FollowRead || len(result.Follows) != 1 || result.Follows[0].Record.ID != followID {
		t.Fatalf("thread open follow read = %t, follows %+v; output %s", result.FollowRead, result.Follows, text)
	}
	row := result.Follows[0]
	if row.State != thread.FollowResult || row.Result == nil || row.Result.ID != answer["id"] || strings.TrimSpace(row.Result.Body) != "Read complete" {
		t.Fatalf("thread open result = %+v", row)
	}
}

func TestOwnerFollowSubjectPromiseAndDrainLine(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	ensureSendSessionAgent(t, base, "builder")
	ensureSendSessionAgent(t, base, "user")
	if err := runOwnerFollow([]string{"--root", base, "--me", "user", "--subject", "Owner promise"}); GetExitCode(err) != ExitUsage {
		t.Fatalf("owner subject error = %v, want usage refusal", err)
	}
	created := runOwnerFollowJSON(t, "follow", "--root", base, "--me", "builder", "--subject", "Ship the fix", "--json")
	followID := created["id"].(string)
	promises, err := openSubjectPromises(base, "builder")
	if err != nil || len(promises) != 1 {
		t.Fatalf("promises = %+v, %v", promises, err)
	}
	text, _ := captureOutput(t, func() error {
		return outputForTurn(false, "builder", nil, nil, forTurnRemaining{}, nil, time.Now(), promises)
	})
	if !strings.Contains(text, "owed: Ship the fix (follow "+followID+")") {
		t.Fatalf("drain line = %q", text)
	}
	jsonText, _ := captureOutput(t, func() error {
		return outputForTurn(true, "builder", nil, nil, forTurnRemaining{}, nil, time.Now(), promises)
	})
	var decoded struct {
		Promises []thread.Follow `json:"promises"`
	}
	if err := json.Unmarshal([]byte(jsonText), &decoded); err != nil || len(decoded.Promises) != 1 {
		t.Fatalf("JSON promises = %+v, %v; output %s", decoded.Promises, err, jsonText)
	}
	errorText, _, err := captureEnvOutput(t, func() error {
		return finishForTurnBatch(nil, "", "builder", nil, errors.New("inbox failed"), func(items []inboxItem) error {
			return outputForTurn(false, "builder", nil, items, forTurnRemaining{}, nil, time.Now(), promises)
		})
	})
	if err == nil || !strings.Contains(errorText, "Ship the fix") {
		t.Fatalf("failed drain output = %q, error %v", errorText, err)
	}
	runSendJSONForTest(t, "--root", base, "--me", "builder", "--to", "user", "--thread", promises[0].Record.Thread, "--kind", "status", "--notify", "passive", "--labels", "done", "--refs", followID, "--body", "done", "--json")
	rows := runOwnerFollowListJSON(t, base, "builder")
	if len(rows) != 1 || rows[0].State != thread.FollowResult || rows[0].Result == nil || rows[0].Result.From != "builder" {
		t.Fatalf("subject follows = %+v", rows)
	}
	promises, err = openSubjectPromises(base, "builder")
	if err != nil || len(promises) != 0 {
		t.Fatalf("kept promises = %+v, %v", promises, err)
	}
}

func TestOwnerUnfollowSubjectUsesFollowWriterSession(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	sessionRoot := filepath.Join(base, "s1")
	configureSendTestRoot(t, base)
	ensureSendSessionAgent(t, base, "user")
	ensureSendSessionAgent(t, sessionRoot, "builder")
	ensureSendSessionAgent(t, sessionRoot, "user")
	created := runOwnerFollowJSON(t, "follow", "--root", sessionRoot, "--me", "builder", "--subject", "Ship the session fix", "--json")
	followID := created["id"].(string)
	runOwnerFollowJSON(t, "unfollow", "--root", base, "--me", "user", "--stop", "--json", followID)
	if _, err := os.Stat(filepath.Join(base, "agents", "builder")); !os.IsNotExist(err) {
		t.Fatalf("base agent mailbox exists after session end: %v", err)
	}
	rows := runOwnerFollowListJSON(t, base, "user")
	if len(rows) != 1 || rows[0].State != thread.FollowEnded {
		t.Fatalf("owner follows = %+v", rows)
	}
	delivery := openDeliveryRootForCLITest(t, sessionRoot)
	_, promises, err := turnOwedWithPromises(delivery, "builder", "s1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	text, _ := captureOutput(t, func() error {
		return outputForTurn(false, "builder", nil, nil, forTurnRemaining{}, nil, time.Now(), promises)
	})
	if strings.Contains(text, "Ship the session fix") {
		t.Fatalf("ended session promise remains in turn output: %q", text)
	}
}

func TestOwnerUnfollowStopNeedsNoResult(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	ensureSendSessionAgent(t, base, "builder")
	ensureSendSessionAgent(t, base, "user")
	request := runSendJSONForTest(t, "--root", base, "--me", "builder", "--to", "user", "--kind", "question", "--body", "Choose", "--json")
	created := runOwnerFollowJSON(t, "follow", "--root", base, "--me", "builder", "--json", request["id"].(string))
	followID := created["id"].(string)
	if err := runOwnerUnfollow([]string{"--root", base, "--me", "user", followID}); GetExitCode(err) != ExitUsage {
		t.Fatalf("Got it without result error = %v, want usage refusal", err)
	}
	runOwnerFollowJSON(t, "unfollow", "--root", base, "--me", "user", "--stop", "--json", followID)
	rows := runOwnerFollowListJSON(t, base, "user")
	if len(rows) != 1 || rows[0].State != thread.FollowEnded || rows[0].End == nil {
		t.Fatalf("stopped follows = %+v", rows)
	}
	follow := rows[0].End.Context["follow"].(map[string]any)
	if _, present := follow["result"]; present {
		t.Fatalf("Stop named a result: %+v", follow)
	}
}

func TestCleanupKeepsLiveFollowEvidenceAndFinalEnd(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := filepath.Join(t.TempDir(), "mail")
	configureSendTestRoot(t, base)
	ensureSendSessionAgent(t, base, "builder")
	ensureSendSessionAgent(t, base, "user")
	request := runSendJSONForTest(t, "--root", base, "--me", "builder", "--to", "user", "--kind", "question", "--body", "Choose", "--json")
	created := runOwnerFollowJSON(t, "follow", "--root", base, "--me", "builder", "--json", request["id"].(string))
	followID := created["id"].(string)
	answer := runSendJSONForTest(t, "--root", base, "--me", "user", "--to", "builder", "--kind", "answer", "--refs", request["id"].(string), "--body", "done", "--json")
	ageMessages := func() {
		t.Helper()
		old := time.Now().Add(-2 * time.Hour)
		if err := filepath.WalkDir(base, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".md" {
				return err
			}
			return os.Chtimes(path, old, old)
		}); err != nil {
			t.Fatal(err)
		}
	}
	ageMessages()
	if _, _, err := captureEnvOutput(t, func() error { return runCleanup([]string{"--root", base, "--history-older-than", "1h", "--yes"}) }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{request["id"].(string), answer["id"].(string), followID} {
		if !cleanupMessageExists(base, id) {
			t.Fatalf("live follow evidence %s was removed", id)
		}
	}
	ended := runOwnerFollowJSON(t, "unfollow", "--root", base, "--me", "user", "--json", followID)
	endID := ended["id"].(string)
	ageMessages()
	if _, _, err := captureEnvOutput(t, func() error { return runCleanup([]string{"--root", base, "--history-older-than", "1h", "--yes"}) }); err != nil {
		t.Fatal(err)
	}
	rows := runOwnerFollowListJSON(t, base, "user")
	if len(rows) != 1 || rows[0].State != thread.FollowEnded {
		t.Fatalf("after cleanup follows = %+v", rows)
	}
	for _, id := range []string{followID, endID} {
		if !cleanupMessageExists(base, id) {
			t.Fatalf("final follow/end record %s was removed", id)
		}
	}
}

func cleanupMessageCount(root string) int {
	count := 0
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && filepath.Ext(path) == ".md" {
			count++
		}
		return err
	})
	return count
}

func cleanupMessageExists(root, id string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == id+".md" {
			found = true
			return fs.SkipAll
		}
		return err
	})
	return found
}

func runOwnerFollowJSON(t *testing.T, command string, args ...string) map[string]any {
	t.Helper()
	stdout, stderr := captureOutput(t, func() error {
		if command == "follow" {
			return runOwnerFollow(args)
		}
		return runOwnerUnfollow(args)
	})
	if stderr != "" {
		t.Fatalf("owner %s stderr = %q", command, stderr)
	}
	var result map[string]any
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("owner %s output %q: %v", command, stdout, err)
	}
	return result
}

func runOwnerFollowListJSON(t *testing.T, root, me string) []thread.Follow {
	t.Helper()
	stdout, _ := captureOutput(t, func() error { return runOwnerFollow([]string{"--root", root, "--me", me, "--json"}) })
	var result struct {
		Follows []thread.Follow `json:"follows"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("follow list output %q: %v", stdout, err)
	}
	return result.Follows
}
