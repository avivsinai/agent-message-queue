package ownerask

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// An earlier message that cannot be dated keeps only the request that refers
// to it as missed, not another request of the same read.
func TestMissedCountsOnlyTheRequestOfAnUndatedEarlierMessage(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	write := func(kind, created string, refs ...string) string {
		t.Helper()
		id, err := format.NewMessageID(time.Now())
		if err != nil {
			t.Fatal(err)
		}
		h := format.Header{Schema: format.CurrentSchema, ID: id, From: "builder", To: []string{thread.HumanHandle},
			Thread: "p2p/builder__user", Kind: kind, Subject: "Ship?", Created: created, Refs: refs}
		raw, err := (format.Message{Header: h, Body: "Ship?"}).Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fsq.AgentInboxNew(root, thread.HumanHandle), id+".md"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		return id
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	undated := write(format.KindQuestion, now, write(format.KindStatus, "not a time"))
	other := write(format.KindQuestion, now)
	found := Open([]thread.ScanRoot{{Root: root, Agents: []string{thread.HumanHandle}}}, time.Time{}, nil)
	if !Missed(found.Skipped, found.Unresolved, undated) {
		t.Fatalf("unresolved = %+v, want the request of the undated message missed", found.Unresolved)
	}
	if Missed(found.Skipped, found.Unresolved, other) {
		t.Fatalf("unresolved = %+v, want the other request not missed", found.Unresolved)
	}
}

func TestMissedMatchesOnlyTheSameRoot(t *testing.T) {
	base := t.TempDir()
	skipped := func(path string) []thread.Skipped { return []thread.Skipped{{Path: path, Error: "permission denied"}} }
	// A root kept by an earlier read can be spelled another way.
	if !Missed(skipped(base+string(filepath.Separator)), nil, "id", base) {
		t.Fatal("a skipped root spelled with a trailing separator is not taken as the same root")
	}
	// Every session lives inside the base root, so a session is not the base.
	if Missed(skipped(filepath.Join(base, "s1")), nil, "id", base) {
		t.Fatal("a skipped session inside the root is taken as the root")
	}
}
