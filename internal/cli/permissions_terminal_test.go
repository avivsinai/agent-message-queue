package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/gateconfig"
	"github.com/avivsinai/agent-message-queue/internal/permlearn"
	"github.com/avivsinai/agent-message-queue/internal/remote/claude"
)

func TestPermissionsTerminalWriteRefused(t *testing.T) {
	home := permissionTestHome(t)
	event := permissionTestEvent(t)
	permissionRecordEvent(t, home, event)
	settings := claude.SettingsPath(home)
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	before := []byte(`{"autoMode":{"allow":["$defaults"]}}`)
	if err := os.WriteFile(settings, before, 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := gateconfig.OpenNativeRoot(amqhome.Under(home))
	if err != nil {
		t.Fatal(err)
	}
	if err := permlearn.Publish(root, "native", event, permissionTestTime(), settings); err != nil {
		_ = root.Close()
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	store := permissionOpenStore(t, home)
	record, err := store.Show(permlearn.Key(event))
	if err != nil || record.Question == nil || record.Question.AutoAllowRule == "" {
		t.Fatalf("published write question = %+v, %v", record.Question, err)
	}
	err = runPermissions([]string{"decide", string(record.Key), "write"})
	if err == nil || !strings.Contains(err.Error(), "use the phone question or board passkey") {
		t.Fatalf("terminal write refusal = %v", err)
	}
	after, err := os.ReadFile(settings)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("terminal write changed settings: before %q, after %q, %v", before, after, err)
	}
	record, err = store.Show(permlearn.Key(event))
	if err != nil || record.Decision != nil {
		t.Fatalf("terminal write recorded a decision: %+v, %v", record.Decision, err)
	}
}
