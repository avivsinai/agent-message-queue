package mailprompt

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func TestPublishPictureRecipientRefusalHasNoWrites(t *testing.T) {
	for _, tc := range []struct {
		name, model, code string
		context           map[string]any
	}{
		{"kimi", "kimi-k2", "recipient_kimi", nil},
		{"unknown", "mystery-model", "recipient_unknown", nil},
		{"metadata cannot bypass", "kimi-k2", "recipient_kimi", map[string]any{"pictures": []any{map[string]any{"ref": "agents/carrier/remote-files/id.png"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := canonicalTempDir(t)
			if err := fsq.EnsureAgentDirs(dir, "destination"); err != nil {
				t.Fatal(err)
			}
			identity, err := fsq.SnapshotDeliveryRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			root, err := fsq.OpenDeliveryRoot(dir, identity)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = root.Close() }()
			record := agentidentity.New("destination", "pi", "", time.Now())
			record.Launch = &agentidentity.LaunchFacts{Model: tc.model}
			if err := agentidentity.Publish(root, record); err != nil {
				t.Fatal(err)
			}
			before := promptTreeDigest(t, dir)
			body := "[image: agents/carrier/remote-files/id_0_abc.png]"
			err = Publish(root, "picture-question", time.Now(), Prompt{To: "destination", From: "carrier", Body: body, Context: tc.context})
			if err == nil || !strings.Contains(err.Error(), "code="+tc.code) {
				t.Fatalf("Publish error = %v, want %s", err, tc.code)
			}
			if _, definite := NotDeliveredReason(err); !definite {
				t.Fatalf("policy refusal is not a definite non-delivery: %v", err)
			}
			if after := promptTreeDigest(t, dir); after != before {
				t.Fatal("refused prompt changed the queue")
			}
			if tc.name == "unknown" {
				if err := Publish(root, "text-question", time.Now(), Prompt{To: "destination", From: "carrier", Body: "ordinary text"}); err != nil {
					t.Fatalf("text-only control refused: %v", err)
				}
			}
		})
	}
}

func promptTreeDigest(t *testing.T, root string) [32]byte {
	t.Helper()
	hash := sha256.New()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		hash.Write([]byte(rel))
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hash.Write(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var out [32]byte
	copy(out[:], hash.Sum(nil))
	return out
}
