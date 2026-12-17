package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
)

func TestManagedPiEnvironmentWithoutPiSessionIDIsAgent(t *testing.T) {
	env := buildCoopExecEnvironment(nil, t.TempDir(), "lead", "pi-session")
	for _, entry := range env {
		if strings.HasPrefix(entry, sessionguard.PiSessionEnv+"=") {
			t.Fatalf("unexpected Pi session marker: %v", env)
		}
	}
	if !sessionguard.InAgentEnvironment(env) {
		t.Fatalf("managed Pi environment is not refused as an agent: %v", env)
	}
}

func TestDirectSeatHostOwnerEnvironment(t *testing.T) {
	root := t.TempDir()
	owner := wakeOwner{PID: 123, ProcessStart: "start", BootID: "boot"}
	env, err := withDirectSeatHostOwner([]string{envSeatHostOwner + "=inherited"}, root, "fixture-alpha", owner, true)
	if err != nil {
		t.Fatal(err)
	}
	var encoded string
	for _, entry := range env {
		if strings.HasPrefix(entry, envSeatHostOwner+"=") {
			if encoded != "" {
				t.Fatalf("duplicate owner entries: %v", env)
			}
			encoded = strings.TrimPrefix(entry, envSeatHostOwner+"=")
		}
	}
	var record seatHostOwner
	if err := json.Unmarshal([]byte(encoded), &record); err != nil {
		t.Fatal(err)
	}
	wantHolder := launch.LocalHolder(owner.PID, owner.ProcessStart, owner.BootID)
	if record.Root != root || record.Handle != "fixture-alpha" || record.Holder != wantHolder {
		t.Fatalf("owner record = %+v", record)
	}

	env, err = withDirectSeatHostOwner([]string{envSeatHostOwner + "=inherited"}, root, "fixture-alpha", owner, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, envSeatHostOwner+"=") {
			t.Fatalf("managed/wake environment retained fallback owner: %v", env)
		}
	}
}

func TestBuildCoopExecEnvironmentMarksManagedSession(t *testing.T) {
	env := buildCoopExecEnvironment(nil, t.TempDir(), "agy", "session")
	want := sessionguard.ManagedSessionEnv + "=1"
	for _, entry := range env {
		if entry == want {
			return
		}
	}
	t.Fatalf("managed environment lacks %q: %v", want, env)
}
