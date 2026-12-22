package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/actiongate"
	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/buzzevent"
	"github.com/avivsinai/agent-message-queue/internal/remote/dialog"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

func TestExternalApprovalPairingCheckedAtSignatureReceiptAndRetry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Second)
	owner := nostr.SecretKey{7}
	root := amqhome.Under(home)
	agent, err := machinecred.Mint(root)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := bodykey.SignAuthTag(owner, agent, bodykey.MachineConditions(base.Add(10*time.Second).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := machinecred.EncodeGrant(agent, "wss://relay.example", *grant)
	if err != nil {
		t.Fatal(err)
	}
	credential, err := machinecred.Enroll(root, raw)
	if err != nil {
		t.Fatal(err)
	}
	request := actiongate.Request{OwnerPubKey: credential.Tag.OwnerPubKey, AgentPubKey: agent,
		PullRequestTarget: "42", PullRequestHead: testPullRequestHead}
	dialogRequest := dialog.Request{ID: dialog.NewID(), ApprovalRequest: "g-0123456789abcdef0123456789abcdef"}
	input := permissionInput{ToolName: "Bash", Cwd: t.TempDir(), ToolInput: testMergeInput()}
	detail := "\"claimed\" checked out at \"/private/worktrees/other\""
	text, complete := externalActionText(input, detail)
	text = pullRequestApprovalText(text, request)
	if !complete {
		t.Fatal("test input is incomplete")
	}
	verify := externalApprovalVerifier(home, input, detail)
	for _, test := range []struct {
		name              string
		created, received time.Duration
		retry             time.Duration
		contentSuffix     string
		valid             bool
	}{
		{name: "all times valid", created: 0, received: time.Second, retry: 2 * time.Second, valid: true},
		{name: "signature at pairing expiry", created: 10 * time.Second, received: time.Second, retry: 2 * time.Second},
		{name: "receipt at pairing expiry", created: 0, received: 10 * time.Second, retry: 2 * time.Second},
		{name: "retry at pairing expiry", created: 0, received: time.Second, retry: 10 * time.Second},
		{name: "signed action has a suffix", created: 0, received: time.Second, retry: 2 * time.Second, contentSuffix: "\nextra"},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := nostr.Event{Kind: 9, Content: dialog.ExternalCommandText(dialogRequest, text) + test.contentSuffix,
				CreatedAt: nostr.Timestamp(base.Add(test.created).Unix())}
			if err := event.Sign(owner); err != nil {
				t.Fatal(err)
			}
			rawEvt, err := event.MarshalJSON()
			if err != nil {
				t.Fatal(err)
			}
			parsedEvt, err := buzzevent.Parse(rawEvt)
			if err != nil {
				t.Fatal(err)
			}
			err = verify(request, dialogRequest, parsedEvt, base.Add(test.received), base.Add(test.retry))
			if (err == nil) != test.valid {
				t.Fatalf("verification error = %v, want valid %t", err, test.valid)
			}
		})
	}
}
