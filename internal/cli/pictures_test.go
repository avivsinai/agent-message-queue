package cli

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	data := out.Bytes()
	if kind == "jpeg" && len(data) > 6 && data[2] == 0xff && data[3] == 0xe0 {
		size := int(binary.BigEndian.Uint16(data[4:6]))
		data = append(append([]byte(nil), data[:2]...), data[2+size:]...)
	}
	return data
}

func pictureTestSource(t *testing.T, dir, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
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
		name, command, body, code string
	}{
		{"send agent raw", "send", pictureTestRaw, "recipient_agent"},
		{"host raw", "host", pictureTestRaw, "recipient_agent"},
		{"handoff second recipient", "handoff", pictureTestRaw, "recipient_agent"},
		{"owner across sessions", "session", pictureTestRaw, "recipient_root"},
		{"text-only control", "send", "ordinary [image: agents/alice/remote-files/id.png] text", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := pictureTestSetup(t, "alice", "destination", reservedHumanHandle)
			if tc.command == "host" {
				if err := os.MkdirAll(filepath.Join(root, "bridge"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "bridge", "host-id"), []byte("box\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.command == "handoff" {
				if err := writeHandoffFixtureQueue(t, root, []string{"alice", "destination", reservedHumanHandle}); err != nil {
					t.Fatal(err)
				}
				request := handoffSend(t, root, "destination", "alice", "todo", "work")
				before := snapshotTreeDigest(t, root)
				err := runHandoff([]string{"--root", root, "--me", "alice", "--id", request, "--to", reservedHumanHandle,
					"--commit", handoffTestCommit, "--body", tc.body})
				assertPictureQueueRefusal(t, err, tc.code, root, before)
				return
			}
			args := []string{"--root", root, "--me", "alice", "--body", tc.body}
			destination := "destination"
			if tc.command == "host" {
				destination = "mac/destination"
			}
			if tc.command == "session" {
				root = filepath.Join(t.TempDir(), "custom-mail")
				ensureSendSessionAgent(t, filepath.Join(root, "cto"), "alice")
				ensureSendSessionAgent(t, filepath.Join(root, "qa"), reservedHumanHandle)
				args = []string{"--root", root, "--from-session", "cto", "--session", "qa", "--me", "alice", "--body", tc.body}
				destination = reservedHumanHandle
			}
			args = append(args, "--to", destination)
			before := snapshotTreeDigest(t, root)
			err := runSend(args)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("text-only send refused: %v", err)
				}
				return
			}
			assertPictureQueueRefusal(t, err, tc.code, root, before)
		})
	}
	t.Run("handoff outgoing guards", func(t *testing.T) {
		root, _ := pictureTestSetup(t, "alice", reservedHumanHandle)
		delivery := openDeliveryRootForCLITest(t, root)
		before := snapshotTreeDigest(t, root)
		err := authorizeOutgoingBody(outgoingMessage{
			command: "handoff", recipients: []string{reservedHumanHandle},
			context: map[string]any{"pictures": []any{}}, sourceFS: delivery, deliveryFS: delivery,
		}, "ordinary text")
		assertPictureQueueRefusal(t, err, "reserved_context", root, before)
		err = authorizeOutgoingBody(outgoingMessage{
			recipients: []string{"destination"}, pictures: make([]picture.Picture, 1), sourceFS: delivery, deliveryFS: delivery,
		}, "ordinary text")
		assertPictureQueueRefusal(t, err, "recipient_agent", root, before)
	})
}
