package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const ownerQuestionGuidance = `{"decision":{"options":[{"label":"Small","pros":["less code"],"cons":["less coverage"]},{"label":"Full","pros":["more coverage"],"cons":["more code"]}],"recommended":"Small","why":"it fixes the reported case","blocking":false}}`

func setOwnerQuestionGuidancePolicy(t *testing.T, root string, enabled bool) {
	t.Helper()
	path := filepath.Join(root, "meta", "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	config["owner_questions"] = map[string]any{"require_guidance": enabled}
	data, err = json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ownerQuestionQualityRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user,other"}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSendOwnerQuestionGuidancePolicy(t *testing.T) {
	withoutGuidance := `{"decision":{"options":[{"label":"Small"},{"label":"Full"}],"blocking":false}}`
	for _, tc := range []struct {
		name         string
		recipient    string
		policy       *bool
		context      string
		wantField    string
		wantPriority string
	}{
		{name: "main default remains compatible", recipient: "user", context: withoutGuidance},
		{name: "explicitly disabled remains compatible", recipient: "user", policy: new(false), context: withoutGuidance},
		{name: "non owner question remains compatible", recipient: "other", policy: new(true), context: withoutGuidance},
		{name: "owner question needs guidance", recipient: "user", policy: new(true), context: withoutGuidance, wantField: "context.decision.recommended"},
		{name: "complete owner question is delivered", recipient: "user", policy: new(true), context: ownerQuestionGuidance, wantPriority: format.PriorityNormal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ownerQuestionQualityRoot(t)
			if tc.policy != nil {
				setOwnerQuestionGuidancePolicy(t, root, *tc.policy)
			}
			err := runSend([]string{"--root", root, "--me", "lead", "--to", tc.recipient, "--kind", "question", "--subject", "Choose a scope", "--body", "Pick one.", "--context", tc.context})
			if tc.wantField == "" {
				if err != nil {
					t.Fatalf("send failed: %v", err)
				}
				if tc.wantPriority != "" {
					entries, readErr := os.ReadDir(filepath.Join(root, "agents", "user", "inbox", "new"))
					if readErr != nil || len(entries) != 1 {
						t.Fatalf("owner inbox entries = %d, err=%v; want one", len(entries), readErr)
					}
					message, readErr := format.ReadMessageFile(filepath.Join(root, "agents", "user", "inbox", "new", entries[0].Name()))
					if readErr != nil {
						t.Fatal(readErr)
					}
					if message.Header.Priority != tc.wantPriority {
						t.Fatalf("priority = %q, want %q", message.Header.Priority, tc.wantPriority)
					}
				}
				return
			}
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), tc.wantField) {
				t.Fatalf("err = %v (exit %d), want a usage error naming %s", err, GetExitCode(err), tc.wantField)
			}
			entries, readErr := os.ReadDir(filepath.Join(root, "agents", "user", "inbox", "new"))
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Fatalf("refused question reached the owner inbox: %d entries", len(entries))
			}
		})
	}
}

func TestReplyOwnerQuestionGuidancePolicy(t *testing.T) {
	root := ownerQuestionQualityRoot(t)
	setOwnerQuestionGuidancePolicy(t, root, true)
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	original := format.Message{Header: format.Header{
		Schema: format.CurrentSchema, ID: id, From: "user", To: []string{"lead"},
		Thread: "p2p/lead__user", Subject: "Choose a scope", Created: now.UTC().Format(time.RFC3339Nano),
		Priority: format.PriorityNormal, Notify: format.NotifyPassive, Kind: format.KindStatus,
	}, Body: "Please give me a complete choice."}
	data, err := original.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deliverToInboxesForTest(t, root, []string{"lead"}, id+".md", data); err != nil {
		t.Fatal(err)
	}
	missingWhy := strings.Replace(ownerQuestionGuidance, `,"why":"it fixes the reported case"`, "", 1)
	args := []string{"--root", root, "--me", "lead", "--id", id, "--kind", "question", "--body", "Choose", "--context", missingWhy}
	err = runReply(args)
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "context.decision.why") {
		t.Fatalf("reply error = %v (exit %d), want a usage error naming context.decision.why", err, GetExitCode(err))
	}
	args[len(args)-1] = ownerQuestionGuidance
	if err := runReply(args); err != nil {
		t.Fatalf("complete owner question reply failed: %v", err)
	}
}
