//go:build unix

package cli

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/picture"
)

func TestPictureSendReply(t *testing.T) {
	root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
	first := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 2, 3))
	second := pictureTestSource(t, source, "two.png", pictureTestBytes(t, "png", 4, 5))
	sent := runSendJSONForTest(t, "--root", root, "--me", "alice", "--to", reservedHumanHandle,
		"--kind", "question", "--body", "Choose a layout", "--picture", first, "--picture", second, "--json")
	id := sent["id"].(string)
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	refs := picture.References(message.Body)
	if len(refs) != 2 || strings.Contains(message.Body, source) || picture.ContextCount(message.Header.Context) != 2 {
		t.Fatalf("picture message body/context = %q / %#v", message.Body, message.Header.Context)
	}
	for i, ref := range refs {
		if !strings.Contains(ref.Name, id+"_"+fmt.Sprint(i)+"_") {
			t.Fatalf("stored name %q lacks message id and index %d", ref.Name, i)
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(ref.Path)))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("stored picture mode = %v, err=%v", info.Mode(), err)
		}
	}
	third := pictureTestSource(t, source, "reply.jpg", pictureTestBytes(t, "jpeg", 6, 7))
	stdout, _, err := captureEnvOutput(t, func() error {
		return runReply([]string{"--root", root, "--me", "alice", "--id", id, "--body", "More detail", "--picture", third, "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.Unmarshal([]byte(stdout), &reply); err != nil {
		t.Fatal(err)
	}
	replyMessage, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), reply["id"].(string)+".md"))
	if err != nil || len(picture.References(replyMessage.Body)) != 1 {
		t.Fatalf("reply pictures = %q, err=%v", replyMessage.Body, err)
	}
}

func TestPictureReplyRejectsExplicitNonQuestionKind(t *testing.T) {
	// Regression: the reply kind override bypassed owner-question picture admission.
	t.Run("status reply to question", func(t *testing.T) {
		root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
		question := runSendJSONForTest(t, "--root", root, "--me", "alice", "--to", reservedHumanHandle,
			"--kind", "question", "--body", "Choose", "--json")
		image := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
		before := snapshotTreeDigest(t, root)
		err := runReply([]string{"--root", root, "--me", "alice", "--id", question["id"].(string),
			"--kind", "status", "--notify", "passive", "--body", "not an answer", "--picture", image})
		assertPictureQueueRefusal(t, err, "owner_question", root, before)
	})
	t.Run("standalone answer", func(t *testing.T) {
		root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
		image := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
		before := snapshotTreeDigest(t, root)
		err := runSend([]string{"--root", root, "--me", "alice", "--to", reservedHumanHandle,
			"--kind", "answer", "--body", "Unsolicited answer", "--picture", image})
		assertPictureQueueRefusal(t, err, "owner_question", root, before)
	})
}

func TestPictureSurvivesSenderMailboxCleanup(t *testing.T) {
	root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
	path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
	sent := runSendJSONForTest(t, "--root", root, "--me", "alice", "--to", reservedHumanHandle,
		"--kind", "question", "--body", "Pick", "--picture", path, "--json")
	id := sent["id"].(string)
	message, err := format.ReadMessageFile(filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), id+".md"))
	if err != nil {
		t.Fatal(err)
	}
	refs := picture.References(message.Body)
	if len(refs) != 1 || refs[0].Handle != reservedHumanHandle {
		t.Fatalf("picture references = %#v", refs)
	}
	if err := runCleanup([]string{"--mailbox", "alice", "--root", root, "--yes"}); err != nil {
		t.Fatalf("sender cleanup refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(refs[0].Path))); err != nil {
		t.Fatalf("sender cleanup removed the owner's picture: %v", err)
	}
}

func pictureTestBatchArgs(t *testing.T, root, source, body string) []string {
	t.Helper()
	args := []string{"--root", root, "--me", "alice", "--to", reservedHumanHandle,
		"--kind", "question", "--body", body}
	for i := 0; i < picture.MaxCount; i++ {
		path := pictureTestSource(t, source, fmt.Sprintf("%d.png", i), pictureTestBytes(t, "png", 1, 1))
		args = append(args, "--picture", path)
	}
	return args
}

func TestPictureRefusesReleasedPhoneTextOverflow(t *testing.T) {
	root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
	args := pictureTestBatchArgs(t, root, source, strings.Repeat("x", 2700))
	before := snapshotTreeDigest(t, root)
	err := runSend(args)
	assertPictureQueueRefusal(t, err, "phone_text", root, before)
	if !strings.Contains(err.Error(), "3500") {
		t.Fatalf("phone limit error does not name 3500 bytes: %v", err)
	}
}

func TestPictureDecisionPhoneTextBound(t *testing.T) {
	const decision = `{"decision":{"options":[{"label":"Yes","summary":"Use it"},{"label":"No","summary":"Stop"}],"recommended":"Yes","why":"Safer","blocking":false}}`
	t.Run("overbound decision refuses", func(t *testing.T) {
		root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
		args := append(pictureTestBatchArgs(t, root, source, strings.Repeat("x", 2550)), "--subject", "Pick", "--context", decision)
		before := snapshotTreeDigest(t, root)
		err := runSend(args)
		assertPictureQueueRefusal(t, err, "phone_text", root, before)
	})
	t.Run("same body without decision sends", func(t *testing.T) {
		root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
		if err := runSend(pictureTestBatchArgs(t, root, source, strings.Repeat("x", 2550))); err != nil {
			t.Fatalf("no-decision body rule regressed: %v", err)
		}
	})
	t.Run("fitting decision sends", func(t *testing.T) {
		root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
		args := append(pictureTestBatchArgs(t, root, source, "Choose"), "--subject", "Pick", "--context", decision)
		if err := runSend(args); err != nil {
			t.Fatalf("fitting decision refused: %v", err)
		}
	})
}

func TestPictureInputRefusalsLeaveQueueUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, code  string
		paths       func(*testing.T, string) []string
		nonQuestion bool
	}{
		{"wrong extension", "extension", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "wrong.jpg", pictureTestBytes(t, "png", 1, 1))}
		}, false},
		{"svg", "type", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "vector.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))}
		}, false},
		{"symlink", "source_type", func(t *testing.T, source string) []string {
			target := pictureTestSource(t, source, "target.png", pictureTestBytes(t, "png", 1, 1))
			link := filepath.Join(source, "link.png")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			return []string{link}
		}, false},
		{"escape", "path_escape", func(t *testing.T, source string) []string {
			outside := t.TempDir()
			return []string{pictureTestSource(t, outside, "outside.png", pictureTestBytes(t, "png", 1, 1))}
		}, false},
		{"hard link", "hard_link", func(t *testing.T, source string) []string {
			target := pictureTestSource(t, source, "target.png", pictureTestBytes(t, "png", 1, 1))
			link := filepath.Join(source, "hard.png")
			if err := os.Link(target, link); err != nil {
				t.Skipf("hard link unavailable: %v", err)
			}
			return []string{link}
		}, false},
		{"oversize", "file_size", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "large.png", make([]byte, picture.MaxFileBytes+1))}
		}, false},
		{"count", "count", func(t *testing.T, source string) []string {
			var paths []string
			for i := 0; i <= picture.MaxCount; i++ {
				paths = append(paths, pictureTestSource(t, source, fmt.Sprintf("%d.png", i), pictureTestBytes(t, "png", 1, 1)))
			}
			return paths
		}, false},
		{"pixels", "pixels", func(t *testing.T, source string) []string {
			data := pictureTestBytes(t, "png", 1, 1)
			binary.BigEndian.PutUint32(data[16:20], 7000)
			binary.BigEndian.PutUint32(data[20:24], 6000)
			binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
			return []string{pictureTestSource(t, source, "huge.png", data)}
		}, false},
		{"non-question", "owner_question", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
			paths := tc.paths(t, source)
			kind := "question"
			if tc.nonQuestion {
				kind = "status"
			}
			args := []string{"--root", root, "--me", "alice", "--to", reservedHumanHandle, "--kind", kind, "--body", "Pick"}
			if tc.nonQuestion {
				args = append(args, "--notify", "passive")
			}
			for _, path := range paths {
				args = append(args, "--picture", path)
			}
			before := snapshotTreeDigest(t, root)
			err := runSend(args)
			assertPictureQueueRefusal(t, err, tc.code, root, before)
			for _, secret := range []string{source, filepath.Base(paths[0]), "<svg"} {
				if secret != "" && strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestPicturePublicationSharesRemovalLock(t *testing.T) {
	root, source := pictureTestSetup(t, "alice", reservedHumanHandle, "idle")
	path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
	delivery := openDeliveryRootForCLITest(t, root)
	lockFile, err := delivery.OpenLockFile("meta", "removing.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockFile.Close() }()
	if err := lock.LockShared(lockFile); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Unlock(lockFile) }()
	if err := runSend([]string{"--root", root, "--me", "alice", "--to", reservedHumanHandle,
		"--kind", "question", "--body", "Pick", "--picture", path}); err != nil {
		t.Fatalf("picture send did not share the publication lock: %v", err)
	}
	if err := runCleanup([]string{"--mailbox", "idle", "--root", root, "--yes"}); err == nil || !strings.Contains(err.Error(), "picture send or another cleanup") {
		t.Fatalf("cleanup during publication = %v, want busy refusal", err)
	}
}

func TestPicturePublishFailureReturnsCommittedAndFinishesSteps(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", jsonOutput), func(t *testing.T) {
			root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
			path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
			args := []string{"--root", root, "--me", "alice", "--to", reservedHumanHandle,
				"--kind", "question", "--body", "Pick", "--picture", path, "--follow-up", "1h"}
			if jsonOutput {
				args = append(args, "--json")
			}
			remote := fsq.AgentRemoteFiles(root, reservedHumanHandle)
			collisionCreated := false
			// The staged name is durable when Store syncs its directory. Create
			// the racing final name at that exact point instead of polling for a
			// staging window that can close before this test is scheduled.
			t.Cleanup(fsq.SetPackageSyncDirFaultForTest(func(dir string) error {
				if collisionCreated || filepath.Clean(dir) != filepath.Clean(remote) {
					return nil
				}
				entries, err := os.ReadDir(remote)
				if err != nil {
					return fmt.Errorf("read staged picture: %w", err)
				}
				for _, entry := range entries {
					if !strings.HasPrefix(entry.Name(), ".incoming-") {
						continue
					}
					final := strings.TrimPrefix(entry.Name(), ".incoming-")
					if err := os.WriteFile(filepath.Join(remote, final), []byte("collision"), 0o600); err != nil {
						return fmt.Errorf("create publish collision: %w", err)
					}
					collisionCreated = true
					break
				}
				return nil
			}))
			stdout, _, err := captureEnvOutput(t, func() error { return runSend(args) })
			if !collisionCreated {
				t.Fatalf("picture store did not reach its staging sync; send error = %v", err)
			}
			var committed *fsq.CommittedDurabilityError
			if !errors.As(err, &committed) || !strings.Contains(err.Error(), "committed delivery") {
				t.Fatalf("publish failure = %v, want committed delivery error", err)
			}
			for _, dir := range []string{fsq.AgentOutboxSent(root, "alice"), fsq.AgentFollowUps(root, "alice"), fsq.AgentInboxNew(root, reservedHumanHandle)} {
				entries, readErr := os.ReadDir(dir)
				if readErr != nil || len(entries) != 1 {
					t.Fatalf("remaining delivery steps did not finish in %s: %v, %v", dir, entries, readErr)
				}
			}
			if jsonOutput {
				var report struct {
					Outbox struct {
						Written bool `json:"written"`
					} `json:"outbox"`
					Delivery struct {
						Delivered     []string `json:"delivered"`
						Indeterminate string   `json:"indeterminate"`
					} `json:"delivery"`
				}
				if err := json.Unmarshal([]byte(stdout), &report); err != nil {
					t.Fatalf("JSON output = %q: %v", stdout, err)
				}
				if !report.Outbox.Written || len(report.Delivery.Delivered) != 1 || report.Delivery.Delivered[0] != reservedHumanHandle || report.Delivery.Indeterminate != reservedHumanHandle {
					t.Fatalf("committed JSON result = %s", stdout)
				}
			}
		})
	}
}

func TestCleanupTmpRemovesOldIncomingUnderPictureLock(t *testing.T) {
	root := newCleanupMailboxRoot(t, reservedHumanHandle)
	dir := fsq.AgentRemoteFiles(root, reservedHumanHandle)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, ".incoming-old.png")
	fresh := filepath.Join(dir, ".incoming-fresh.png")
	published := filepath.Join(dir, strings.Repeat("a", 64)+".png")
	ordinary := filepath.Join(dir, "notes.txt")
	for _, path := range []string{old, fresh, published, ordinary} {
		if err := os.WriteFile(path, []byte("staged"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-2 * time.Hour)
	for _, path := range []string{old, published, ordinary} {
		if err := os.Chtimes(path, oldTime, oldTime); err != nil {
			t.Fatal(err)
		}
	}
	delivery := openDeliveryRootForCLITest(t, root)
	lockFile, err := delivery.OpenLockFile("meta", "removing.lock", 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockFile.Close() }()
	if err := lock.LockShared(lockFile); err != nil {
		t.Fatal(err)
	}
	if err := runCleanup([]string{"--root", root, "--tmp-older-than", "1h", "--yes"}); GetExitCode(err) != ExitActionRequired {
		t.Fatalf("tmp cleanup did not wait for the picture lock: %v", err)
	}
	if err := lock.Unlock(lockFile); err != nil {
		t.Fatal(err)
	}
	if err := runCleanup([]string{"--root", root, "--tmp-older-than", "1h", "--yes"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("old incoming picture survived: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("fresh incoming picture removed: %v", err)
	}
	for _, path := range []string{published, ordinary} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("non-staging file removed by tmp cleanup: %v", err)
		}
	}
}

func TestPictureRollbackOnlyBeforeInboxCommit(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		failDir               func(string) string
		wantInbox, wantStored bool
	}{
		{"uncommitted inbox rolls back", func(root string) string { return fsq.AgentInboxNew(root, reservedHumanHandle) }, false, false},
		{"outbox failure keeps committed pictures", func(root string) string { return fsq.AgentOutboxSent(root, "alice") }, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
			path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
			blocked := tc.failDir(root)
			if err := os.Chmod(blocked, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(blocked, 0o700) })
			err := runSend([]string{"--root", root, "--me", "alice", "--to", reservedHumanHandle,
				"--kind", "question", "--body", "Pick", "--picture", path})
			if err == nil && !tc.wantInbox {
				t.Fatal("inbox send succeeded despite blocked message write")
			}
			entries, readErr := os.ReadDir(fsq.AgentRemoteFiles(root, reservedHumanHandle))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantStored != (len(entries) == 1) {
				t.Fatalf("stored pictures = %v, want one=%t (send err=%v)", entries, tc.wantStored, err)
			}
			inboxEntries, readErr := os.ReadDir(fsq.AgentInboxNew(root, reservedHumanHandle))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if tc.wantInbox != (len(inboxEntries) == 1) {
				t.Fatalf("inbox entries = %v, want delivered=%t", inboxEntries, tc.wantInbox)
			}
		})
	}
}
