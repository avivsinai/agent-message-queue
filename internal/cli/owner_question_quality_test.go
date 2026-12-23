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
		kind         string
		notify       string
		context      string
		wantField    string
		wantPriority string
	}{
		{name: "main default remains compatible", recipient: "user", context: withoutGuidance},
		{name: "explicitly disabled remains compatible", recipient: "user", policy: new(false), context: withoutGuidance},
		{name: "non owner question remains compatible", recipient: "other", policy: new(true), context: withoutGuidance},
		{name: "owner question needs guidance", recipient: "user", policy: new(true), context: withoutGuidance, wantField: "context.decision.recommended"},
		{name: "complete owner question is delivered", recipient: "user", policy: new(true), context: ownerQuestionGuidance, wantPriority: format.PriorityNormal},
		{name: "other owner kinds remain compatible", recipient: "user", kind: "status", notify: "passive", policy: new(true), context: withoutGuidance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ownerQuestionQualityRoot(t)
			if tc.policy != nil {
				setOwnerQuestionGuidancePolicy(t, root, *tc.policy)
			}
			kind := tc.kind
			if kind == "" {
				kind = "question"
			}
			args := []string{"--root", root, "--me", "lead", "--to", tc.recipient, "--kind", kind, "--subject", "Choose a scope", "--body", "Pick one.", "--context", tc.context}
			if tc.notify != "" {
				args = append(args, "--notify", tc.notify)
			}
			err := runSend(args)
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

func TestSendOwnerQuestionGuidanceRejectsWrongPolicyType(t *testing.T) {
	root := ownerQuestionQualityRoot(t)
	setOwnerQuestionGuidancePolicy(t, root, true)
	path := filepath.Join(root, "meta", "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data = []byte(strings.Replace(string(data), `"require_guidance":true`, `"require_guidance":"true"`, 1))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = runSend([]string{"--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--subject", "Choose", "--body", "Pick one.", "--context", ownerQuestionGuidance})
	want := "owner_questions.require_guidance in meta/config.json must be true or false"
	if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "cannot unmarshal") {
		t.Fatalf("wrong policy type error = %v, want plain %q", err, want)
	}
}

func deliverOwnerGuidanceOriginal(t *testing.T, root string) string {
	t.Helper()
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
	return id
}

func TestReplyOwnerQuestionGuidancePolicy(t *testing.T) {
	root := ownerQuestionQualityRoot(t)
	setOwnerQuestionGuidancePolicy(t, root, true)
	id := deliverOwnerGuidanceOriginal(t, root)
	missingWhy := strings.Replace(ownerQuestionGuidance, `,"why":"it fixes the reported case"`, "", 1)
	args := []string{"--root", root, "--me", "lead", "--id", id, "--kind", "question", "--body", "Choose", "--context", missingWhy}
	err := runReply(args)
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "context.decision.why") {
		t.Fatalf("reply error = %v (exit %d), want a usage error naming context.decision.why", err, GetExitCode(err))
	}
	args[len(args)-1] = ownerQuestionGuidance
	if err := runReply(args); err != nil {
		t.Fatalf("complete owner question reply failed: %v", err)
	}
}

// Review finding: owner questions without structured options gave no send-time guidance, leaving board cards without choice buttons.
func TestOwnerQuestionWithoutOptionsWarns(t *testing.T) {
	const warning = "warning: owner question has no options; add --context @decision.json: {\"decision\":{\"options\":[{\"label\":\"A\"},{\"label\":\"B\"}]}}; 2 to 6 options for board buttons\n"
	for _, tc := range []struct {
		name        string
		operation   string
		recipient   string
		context     string
		wantWarning bool
	}{
		{name: "send without options", operation: "send", recipient: "user", wantWarning: true},
		{name: "send with options", operation: "send", recipient: "user", context: ownerQuestionGuidance},
		{name: "owner audit with its own buttons", operation: "send", recipient: "user", context: `{"owner_audit":{"task":"task","findings":[]}}`},
		{name: "send to another agent", operation: "send", recipient: "other"},
		{name: "reply without options", operation: "reply", recipient: "user", wantWarning: true},
		{name: "reply with options", operation: "reply", recipient: "user", context: ownerQuestionGuidance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := ownerQuestionQualityRoot(t)
			args := []string{"--root", root, "--me", "lead", "--kind", "question", "--subject", "Choose", "--body", "Pick one.", "--json"}
			if tc.name == "owner audit with its own buttons" {
				args = append(args, "--labels", "owner-audit")
			}
			if tc.operation == "send" {
				args = append(args, "--to", tc.recipient)
			} else {
				args = append(args, "--id", deliverOwnerGuidanceOriginal(t, root))
			}
			if tc.context != "" {
				args = append(args, "--context", tc.context)
			}
			stdout, stderr, err := captureEnvOutput(t, func() error {
				if tc.operation == "send" {
					return runSend(args)
				}
				return runReply(args)
			})
			if err != nil {
				t.Fatalf("%s failed: %v", tc.operation, err)
			}
			wantStderr := ""
			if tc.wantWarning {
				wantStderr = warning
			}
			if stderr != wantStderr {
				t.Fatalf("stderr = %q, want %q", stderr, wantStderr)
			}
			var result map[string]any
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatalf("stdout is not JSON: %v; stdout=%q", err, stdout)
			}
			if _, present := result["warning"]; present {
				t.Fatalf("JSON result gained a warning field: %s", stdout)
			}
			entries, err := os.ReadDir(filepath.Join(root, "agents", tc.recipient, "inbox", "new"))
			if err != nil || len(entries) != 1 {
				t.Fatalf("recipient inbox entries = %d, err=%v; want one", len(entries), err)
			}
			message, err := format.ReadMessageFile(filepath.Join(root, "agents", tc.recipient, "inbox", "new", entries[0].Name()))
			if err != nil {
				t.Fatal(err)
			}
			if message.Header.Kind != format.KindQuestion || message.Body != "Pick one.\n" {
				t.Fatalf("delivered message changed: kind=%q body=%q", message.Header.Kind, message.Body)
			}
			_, hasOptions := message.Header.Context["decision"]
			wantOptions := tc.context != "" && tc.name != "owner audit with its own buttons"
			if hasOptions != wantOptions {
				t.Fatalf("delivered context decision presence = %v, want %v", hasOptions, wantOptions)
			}
		})
	}
}

func TestOwnerQuestionGuidanceUsesBaseConfigForSession(t *testing.T) {
	for _, operation := range []string{"send", "reply"} {
		t.Run(operation, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), ".agent-mail")
			if err := runInit([]string{"--root", base, "--agents", "lead,user,other"}); err != nil {
				t.Fatal(err)
			}
			setOwnerQuestionGuidancePolicy(t, base, true)
			session := filepath.Join(base, "collab")
			if err := runInit([]string{"--root", session, "--agents", "lead,user,other"}); err != nil {
				t.Fatal(err)
			}
			missingWhy := strings.Replace(ownerQuestionGuidance, `,"why":"it fixes the reported case"`, "", 1)
			var err error
			wantField := "context.decision.recommended"
			if operation == "send" {
				missingRecommendation := strings.Replace(missingWhy, `"recommended":"Small",`, "", 1)
				err = runSend([]string{"--root", session, "--me", "lead", "--to", "user", "--kind", "question", "--subject", "Choose", "--body", "Pick one.", "--context", missingRecommendation})
			} else {
				id := deliverOwnerGuidanceOriginal(t, session)
				err = runReply([]string{"--root", session, "--me", "lead", "--id", id, "--kind", "question", "--body", "Choose", "--context", missingWhy})
				wantField = "context.decision.why"
			}
			if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), wantField) {
				t.Fatalf("session %s error = %v (exit %d), want base-policy refusal naming %s", operation, err, GetExitCode(err), wantField)
			}
		})
	}
}
