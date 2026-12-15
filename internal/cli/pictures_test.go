package cli

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/picture"
)

const pictureTestRaw = "[image: agents/alice/remote-files/2026-01-01T00-00-00.000Z_pid1_a_0_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png]"

func pictureTestBytes(t *testing.T, kind string, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	var out bytes.Buffer
	var err error
	if kind == "jpeg" {
		err = jpeg.Encode(&out, img, nil)
	} else {
		err = png.Encode(&out, img)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func pictureTestSource(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func pictureTestIdentity(t *testing.T, root, handle, model string) {
	t.Helper()
	record := agentidentity.New(handle, "pi", "", time.Now())
	record.Launch = &agentidentity.LaunchFacts{Model: model}
	if err := agentidentity.Publish(openDeliveryRootForCLITest(t, root), record); err != nil {
		t.Fatal(err)
	}
}

func pictureTestSetup(t *testing.T, agents ...string) (root, source string) {
	t.Helper()
	root = initializedSendMailboxRoot(t, agents...)
	source = t.TempDir()
	t.Chdir(source)
	return root, source
}

func assertPictureQueueRefusal(t *testing.T, err error, code, root string, before string) {
	t.Helper()
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "code="+code) {
		t.Fatalf("error = %v (exit %d), want %s", err, GetExitCode(err), code)
	}
	if after := snapshotTreeDigest(t, root); after != before {
		t.Fatal("refused picture message changed the queue")
	}
}

func TestPictureSendReplyAndCleanupRetention(t *testing.T) {
	root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
	first := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 2, 3))
	second := pictureTestSource(t, source, "two.png", pictureTestBytes(t, "png", 4, 5))
	sent := runSendJSONForTest(t, "--root", root, "--me", "alice", "--to", reservedHumanHandle,
		"--kind", "question", "--body", "Choose a layout", "--picture", first, "--picture", second, "--json")
	id := sent["id"].(string)
	messagePath := filepath.Join(fsq.AgentInboxNew(root, reservedHumanHandle), id+".md")
	message, err := format.ReadMessageFile(messagePath)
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
		path := filepath.Join(root, filepath.FromSlash(ref.Path))
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("stored picture mode = %v, err=%v", info.Mode(), err)
		}
		old := time.Now().Add(-2 * time.Hour)
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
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
	if _, _, err := captureEnvOutput(t, func() error {
		return runCleanup([]string{"--root", root, "--history-older-than", "1h", "--yes"})
	}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range refs {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(ref.Path))); err != nil {
			t.Fatalf("unread question picture removed: %v", err)
		}
	}
}

func TestPictureInputRefusalsLeaveQueueUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		paths      func(*testing.T, string) []string
	}{
		{"wrong extension", "extension", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "wrong.jpg", pictureTestBytes(t, "png", 1, 1))}
		}},
		{"svg", "type", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "vector.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))}
		}},
		{"symlink", "source_type", func(t *testing.T, source string) []string {
			target := pictureTestSource(t, source, "target.png", pictureTestBytes(t, "png", 1, 1))
			link := filepath.Join(source, "link.png")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			return []string{link}
		}},
		{"escape", "path_escape", func(t *testing.T, source string) []string {
			outside := t.TempDir()
			return []string{pictureTestSource(t, outside, "outside.png", pictureTestBytes(t, "png", 1, 1))}
		}},
		{"hard link", "hard_link", func(t *testing.T, source string) []string {
			target := pictureTestSource(t, source, "target.png", pictureTestBytes(t, "png", 1, 1))
			link := filepath.Join(source, "hard.png")
			if err := os.Link(target, link); err != nil {
				t.Skipf("hard link unavailable: %v", err)
			}
			return []string{link}
		}},
		{"oversize", "file_size", func(t *testing.T, source string) []string {
			return []string{pictureTestSource(t, source, "large.png", make([]byte, picture.MaxFileBytes+1))}
		}},
		{"count", "count", func(t *testing.T, source string) []string {
			var paths []string
			for i := 0; i <= picture.MaxCount; i++ {
				paths = append(paths, pictureTestSource(t, source, fmt.Sprintf("%d.png", i), pictureTestBytes(t, "png", 1, 1)))
			}
			return paths
		}},
		{"total", "total_size", func(t *testing.T, source string) []string {
			data := pictureTestBytes(t, "png", 1, 1)
			data = append(data, make([]byte, picture.MaxFileBytes-len(data))...)
			var paths []string
			for i := 0; i <= picture.MaxCount; i++ {
				paths = append(paths, pictureTestSource(t, source, fmt.Sprintf("%d.png", i), data))
			}
			return paths
		}},
		{"pixels", "pixels", func(t *testing.T, source string) []string {
			data := pictureTestBytes(t, "png", 1, 1)
			binary.BigEndian.PutUint32(data[16:20], 7000)
			binary.BigEndian.PutUint32(data[20:24], 6000)
			binary.BigEndian.PutUint32(data[29:33], crc32.ChecksumIEEE(data[12:29]))
			return []string{pictureTestSource(t, source, "huge.png", data)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, source := pictureTestSetup(t, "alice", reservedHumanHandle)
			paths := tc.paths(t, source)
			before := snapshotTreeDigest(t, root)
			args := []string{"--root", root, "--me", "alice", "--to", reservedHumanHandle, "--kind", "question", "--body", "Pick"}
			for _, path := range paths {
				args = append(args, "--picture", path)
			}
			err := runSend(args)
			assertPictureQueueRefusal(t, err, tc.code, root, before)
			for _, secret := range []string{source, filepath.Base(paths[0]), "vector.svg", "<svg"} {
				if secret != "" && strings.Contains(err.Error(), secret) {
					t.Fatalf("error leaked %q: %v", secret, err)
				}
			}
		})
	}
}

func TestPictureRecipientRefusalsLeaveQueueUnchanged(t *testing.T) {
	for _, tc := range []struct {
		name, model, code string
	}{
		{"kimi", "moonshotai/kimi-k2", "recipient_kimi"},
		{"unknown", "mystery-model", "recipient_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, raw := range []bool{false, true} {
				t.Run(fmt.Sprintf("raw=%t", raw), func(t *testing.T) {
					root, source := pictureTestSetup(t, "alice", "destination", reservedHumanHandle)
					pictureTestIdentity(t, root, "destination", tc.model)
					body := "text only"
					args := []string{"--root", root, "--me", "alice", "--to", "destination", "--body", body}
					if raw {
						args[7] = pictureTestRaw
					} else {
						path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
						args = append(args, "--picture", path)
					}
					before := snapshotTreeDigest(t, root)
					err := runSend(args)
					assertPictureQueueRefusal(t, err, tc.code, root, before)
					if tc.name == "unknown" && !raw {
						if err := runSend([]string{"--root", root, "--me", "alice", "--to", "destination", "--body", "ordinary text"}); err != nil {
							t.Fatalf("text-only control refused: %v", err)
						}
					}
				})
			}
		})
	}
}

func TestPictureReplyRecipientRefusalLeavesQueueUnchanged(t *testing.T) {
	for _, tc := range []struct{ model, code string }{{"kimi-k2", "recipient_kimi"}, {"mystery-model", "recipient_unknown"}} {
		root, source := pictureTestSetup(t, "alice", "destination")
		pictureTestIdentity(t, root, "destination", tc.model)
		opener := runSendJSONForTest(t, "--root", root, "--me", "destination", "--to", "alice", "--kind", "question", "--body", "question", "--json")
		path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
		before := snapshotTreeDigest(t, root)
		err := runReply([]string{"--root", root, "--me", "alice", "--id", opener["id"].(string), "--body", "answer", "--picture", path})
		assertPictureQueueRefusal(t, err, tc.code, root, before)
	}
}

func TestPictureRawBridgeRefusalLeavesQueueUnchanged(t *testing.T) {
	root, _ := pictureTestSetup(t, "alice")
	if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshotTreeDigest(t, root)
	err := runSend([]string{"--root", root, "--me", "alice", "--to", "mac/destination", "--body", pictureTestRaw})
	assertPictureQueueRefusal(t, err, "recipient_unknown", root, before)
}
