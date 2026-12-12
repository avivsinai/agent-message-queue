package instruction

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

// A coarse filesystem timestamp and unchanged directory size must not hide a
// promotion or settings write between two record locks. This reproduces the
// deletion reported in the fourth capture-retention review.
func TestPrunePassReplansAfterWriterWithUnchangedDirectoryStamp(t *testing.T) {
	for _, mode := range []string{"promotion", "settings", "agent-reference"} {
		t.Run(mode, func(t *testing.T) {
			root, _, cfg, input := captureFixture(t)
			cfg.MaxAgeSeconds = 60
			if err := WriteCaptureConfig(root, cfg); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for i := 0; i < 4; i++ {
				id := fmt.Sprintf("2026-01-02T03-04-05.%03dZ_pid123_exp%05d", i, i)
				ids = append(ids, id)
				writeExpiredPruneRecord(t, root, cfg, id, input.ObservedAt.Add(-time.Hour))
			}
			sentRel := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
			sentAbs := filepath.Join(root.Base(), sentRel)
			filler := filepath.Join(sentAbs, "zz-filler.tmp")
			if err := os.WriteFile(filler, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			calls := 0
			lock := func(commit func() error) error {
				calls++
				if calls == 2 {
					before, err := os.Stat(sentAbs)
					if err != nil {
						t.Fatal(err)
					}
					if mode == "promotion" {
						if err := WithOwnerEvidenceLock(root, func() error {
							writeLifecycleMessage(t, root, format.Message{Header: format.Header{
								Schema: format.CurrentSchema, ID: "2026-01-02T03-04-09.000Z_pid123_promote1",
								From: thread.HumanHandle, To: []string{"lead"}, Thread: CaptureThread,
								Kind: format.KindDecision, Created: input.ObservedAt.Format(time.RFC3339Nano),
								Refs: []string{ids[3]}}, Body: "promote the captured evidence\n"})
							return nil
						}); err != nil {
							t.Fatal(err)
						}
					} else if mode == "agent-reference" {
						if err := WithOwnerEvidenceLock(root, func() error {
							msg := format.Message{Header: format.Header{Schema: format.CurrentSchema,
								ID: "2026-01-02T03-04-09.000Z_pid77_agentref1", From: "lead", To: []string{thread.HumanHandle},
								Thread: "p2p/lead__user", Created: input.ObservedAt.Format(time.RFC3339Nano), Refs: []string{ids[3]}},
								Body: "re: your instruction, done\n"}
							data, err := msg.Marshal()
							if err != nil {
								return err
							}
							_, err = fsq.DeliverToInbox(root, thread.HumanHandle, msg.Header.ID+".md", data)
							return err
						}); err != nil {
							t.Fatal(err)
						}
					} else {
						next := cfg
						next.MaxAgeSeconds = 7 * 24 * 3600
						if err := WriteCaptureConfig(root, next); err != nil {
							t.Fatal(err)
						}
					}
					if err := os.Remove(filler); err != nil {
						t.Fatal(err)
					}
					if err := os.Chtimes(sentAbs, before.ModTime(), before.ModTime()); err != nil {
						t.Fatal(err)
					}
				}
				return WithOwnerEvidenceLock(root, commit)
			}
			removed, err := pruneEvidenceBatch(root, "lead", input.ObservedAt, "", false, false, nil, 0, lock)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := root.Stat(filepath.Join(sentRel, ids[3]+".md")); err != nil {
				t.Fatalf("writer between locks lost newly protected evidence: %v", err)
			}
			wantRemoved := 3
			if mode == "settings" {
				wantRemoved = 1
			}
			if len(removed) != wantRemoved {
				t.Fatalf("removed %d records, want %d", len(removed), wantRemoved)
			}
		})
	}
}
