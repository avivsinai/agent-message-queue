package cli

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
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

func TestPicturePolicyWiring(t *testing.T) {
	for _, tc := range []struct {
		name, command, model, body, code string
	}{
		{"send attachment unsupported", "send", "unsupported-model", "", "recipient_unknown"},
		{"send raw unsupported", "send", "unsupported-model", pictureTestRaw, "recipient_unknown"},
		{"send attachment unknown", "send", "mystery-model", "", "recipient_unknown"},
		{"send raw unknown", "send", "mystery-model", pictureTestRaw, "recipient_unknown"},
		{"reply attachment unsupported", "reply", "unsupported-model", "", "recipient_unknown"},
		{"reply attachment unknown", "reply", "mystery-model", "", "recipient_unknown"},
		{"host raw", "host", "", pictureTestRaw, "recipient_unknown"},
		{"handoff raw", "handoff", "unsupported-model", pictureTestRaw, "recipient_unknown"},
		{"text-only control", "send", "mystery-model", "ordinary text", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, source := pictureTestSetup(t, "alice", "destination", reservedHumanHandle)
			if tc.command != "host" {
				pictureTestIdentity(t, root, "destination", tc.model)
			}
			if tc.command == "host" {
				if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.command == "handoff" {
				if err := writeHandoffFixtureQueue(t, root, []string{"alice", "destination", "requester"}); err != nil {
					t.Fatal(err)
				}
				request := handoffSend(t, root, "requester", "alice", "todo", "work")
				beforeInbox := inboxCount(t, root, "destination")
				beforeOutbox := len(mustReadDir(t, fsq.AgentOutboxSent(root, "alice")))
				err := runHandoff([]string{"--root", root, "--me", "alice", "--id", request, "--to", "destination",
					"--commit", handoffTestCommit, "--body", tc.body})
				if err == nil || !strings.Contains(err.Error(), "code="+tc.code) {
					t.Fatalf("handoff error = %v, want %s", err, tc.code)
				}
				if inboxCount(t, root, "destination") != beforeInbox || len(mustReadDir(t, fsq.AgentOutboxSent(root, "alice"))) != beforeOutbox {
					t.Fatal("refused handoff delivered a review or notice")
				}
				return
			}
			attachment := tc.body == ""
			args := []string{"--root", root, "--me", "alice", "--body", tc.body}
			if attachment {
				args[5] = "question"
			}
			var opener string
			switch tc.command {
			case "send", "host":
				destination := "destination"
				if tc.command == "host" {
					destination = "mac/destination"
				}
				args = append(args, "--to", destination)
			case "reply":
				opener = runSendJSONForTest(t, "--root", root, "--me", "destination", "--to", "alice", "--kind", "question", "--body", "question", "--json")["id"].(string)
				args = append(args, "--id", opener)
			}
			if attachment {
				path := pictureTestSource(t, source, "one.png", pictureTestBytes(t, "png", 1, 1))
				args = append(args, "--picture", path)
			}
			before := snapshotTreeDigest(t, root)
			var err error
			if tc.command == "reply" {
				err = runReply(args)
			} else {
				err = runSend(args)
			}
			if tc.code == "" {
				if err != nil {
					t.Fatalf("text-only send refused: %v", err)
				}
				return
			}
			assertPictureQueueRefusal(t, err, tc.code, root, before)
		})
	}
}
