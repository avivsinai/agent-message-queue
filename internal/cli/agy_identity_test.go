package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agentidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestObserveAgyConversationBindsAgySeatAndRejectsForeignHarness(t *testing.T) {
	home := t.TempDir()
	if real, err := filepath.EvalSymlinks(home); err == nil {
		home = real
	}
	t.Setenv("HOME", home)

	baseRoot := filepath.Join(home, "repo", ".agent-mail")
	sessionRoot := filepath.Join(baseRoot, "session1")
	for _, handle := range []string{"agy", "claude"} {
		if err := os.MkdirAll(filepath.Join(sessionRoot, "agents", handle), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rootID, err := resolveTreeIdentityToken(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	baseRootID, err := resolveTreeIdentityToken(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(sessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(sessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	if err := agentidentity.Publish(deliveryRoot, agentidentity.New("agy", harness.Agy, "", time.Now())); err != nil {
		t.Fatal(err)
	}
	if err := agentidentity.Publish(deliveryRoot, agentidentity.New("claude", harness.Claude, "", time.Now())); err != nil {
		t.Fatal(err)
	}

	appData := filepath.Join(home, "agy-data")
	convID := "33333333-3333-4333-8333-333333333333"
	transcript := harnessidentity.AgyTranscriptPath(appData, convID)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("ANTIGRAVITY_AGENT", "1")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", convID)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", appData)
	t.Setenv(envRoot, sessionRoot)
	t.Setenv(envRootID, rootID)
	t.Setenv(envBaseRoot, baseRoot)
	t.Setenv(envBaseRootID, baseRootID)
	t.Setenv(envSession, "session1")

	// Inherited ANTIGRAVITY_* env inside a Claude seat must not bind Claude.
	t.Setenv(envMe, "claude")
	observeAgyConversation([]string{"who"})
	sources := loadConversationSources(time.Now())
	if got := sources.forSession(sessionRoot, []string{"agy", "claude"}); len(got) != 0 {
		t.Fatalf("foreign harness bound agy conversation: %+v", got)
	}

	// Mismatched root vs base/session pin must not bind even when both tree IDs exist.
	otherRoot := filepath.Join(home, "other-repo", ".agent-mail", "session1")
	if err := os.MkdirAll(filepath.Join(otherRoot, "agents", "agy"), 0o700); err != nil {
		t.Fatal(err)
	}
	otherRootID, err := resolveTreeIdentityToken(otherRoot)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(envMe, "agy")
	t.Setenv(envRoot, otherRoot)
	t.Setenv(envRootID, otherRootID)
	observeAgyConversation([]string{"who"})
	sources = loadConversationSources(time.Now())
	if got := sources.forSession(otherRoot, []string{"agy"}); len(got) != 0 {
		t.Fatalf("mismatched root-under-base bound agy conversation: %+v", got)
	}
	t.Setenv(envRoot, sessionRoot)
	t.Setenv(envRootID, rootID)

	// --ignore-session-pin must not bind.
	observeAgyConversation([]string{"who", "--ignore-session-pin"})
	sources = loadConversationSources(time.Now())
	if got := sources.forSession(sessionRoot, []string{"agy", "claude"}); len(got) != 0 {
		t.Fatalf("--ignore-session-pin bound agy conversation: %+v", got)
	}

	// An authenticated pinned agy seat binds cleanly with its transcript path.
	observeAgyConversation([]string{"who"})
	sources = loadConversationSources(time.Now())
	convs := sources.forSession(sessionRoot, []string{"agy", "claude"})
	if len(convs) != 1 {
		t.Fatalf("forSession conversations = %+v, want 1", convs)
	}
	got := convs[0]
	if got.Handle != "agy" || got.Provider != launch.AgyProvider || got.ID != convID || got.State != conversationReady || got.Source != "agy-env" || got.SessionFile != transcript {
		t.Fatalf("conversation = %+v, want ready agy-env with session_file %q", got, transcript)
	}

	// Session listing must match canonical root before persisted file ID so a
	// binding on another path with the same file ID cannot leak across roots.
	foreignSources := conversationSources{
		now: time.Now(),
		agy: []harnessidentity.AgyBinding{{
			AgyBindingRecord: harnessidentity.AgyBindingRecord{
				Schema:         1,
				ConversationID: "77777777-7777-4777-8777-777777777777",
				Root:           filepath.Join(home, "other-volume", "session1"),
				Me:             "agy",
				RootID:         rootID,
			},
			Bound: time.Now(),
		}},
	}
	if leaked := foreignSources.agyConversations(sessionRoot, rootID); len(leaked) != 0 {
		t.Fatalf("agyConversations matched binding at a different canonical root: %+v", leaked)
	}
}
