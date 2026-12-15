package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
)

func TestPromptEndpointsRequireTheExactLiveNativeBinding(t *testing.T) {
	root := t.TempDir()
	const session = "2026-12-15T00-00-00-000Z_01234567-0123-0123-0123-0123456789ab"
	const generation = "01234567-0123-0123-0123-0123456789ab"
	stateDir := filepath.Join(root, "extensions", "remote")
	dir := bridgePath(root, "lead", piWire)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := map[string]any{"protocol": piWire.protocol, "live": true, "pid": os.Getpid(),
		"at": time.Now().UTC().Format(time.RFC3339Nano), "session_generation": generation,
		"surface": "tui", "has_ui": true,
		"bridge_revision": 13, "session_id": session, "prompt_state_dir": stateDir, "prompt_target": "pi:lead"}
	write := func() {
		data, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	baseline := make(map[string]any, len(record))
	for key, value := range record {
		baseline[key] = value
	}
	write()
	endpoints := PromptEndpoints(root, session, "pi:lead", generation)
	if len(endpoints) != 1 || endpoints[0] != (PromptEndpoint{StateDir: stateDir, Target: "pi:lead", Instance: generation}) {
		t.Fatalf("exact discovery = %#v", endpoints)
	}
	attachment, err := New("pi:lead", "lead", bridgeDir{dir: dir, root: root, names: piWire})
	if err != nil {
		t.Fatal(err)
	}
	if got := attachment.PromptInstance(); got != generation {
		t.Fatalf("PromptInstance = %q", got)
	}
	otherDir := bridgePath(root, "other", piWire)
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	other := make(map[string]any, len(record))
	for key, value := range record {
		other[key] = value
	}
	other["session_generation"] = "11111111-1111-4111-8111-111111111111"
	other["prompt_target"] = "pi:other"
	data, err := json.Marshal(other)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(otherDir, "bridge.liveness"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := PromptEndpoints(root, session, "pi:lead", generation); len(got) != 1 || got[0].Target != "pi:lead" || got[0].Instance != generation {
		t.Fatalf("duplicate native session discovery = %#v", got)
	}
	if got := PromptEndpoints(root, session, "pi:other", generation); len(got) != 0 {
		t.Fatalf("mismatched originating generation discovered = %#v", got)
	}
	for name, change := range map[string]func(){
		"wrong target":       func() { record["prompt_target"] = "pi:other" },
		"wrong generation":   func() { record["session_generation"] = "unpinned" },
		"noncanonical state": func() { record["prompt_state_dir"] = t.TempDir() },
		"wrong session":      func() { record["session_id"] = "other-session" },
		"missing endpoint":   func() { delete(record, "prompt_state_dir") },
	} {
		t.Run(name, func(t *testing.T) {
			record = make(map[string]any, len(baseline))
			for key, value := range baseline {
				record[key] = value
			}
			change()
			write()
			if got := PromptEndpoints(root, session, "pi:lead", generation); len(got) != 0 {
				t.Fatalf("discovery = %#v", got)
			}
		})
	}

	controlRoot := t.TempDir()
	controlDir := bridgePath(controlRoot, "lead", piWire)
	if err := os.MkdirAll(controlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	control := make(map[string]any, len(baseline))
	for key, value := range baseline {
		control[key] = value
	}
	control["prompt_state_dir"] = filepath.Join(controlRoot, "extensions", "remote")
	controlData, err := json.Marshal(control)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(controlDir, "bridge.liveness"), controlData, 0o600); err != nil {
		t.Fatal(err)
	}
	controlAttachment, err := New("pi:lead", "lead", bridgeDir{dir: controlDir, root: controlRoot, names: piWire})
	if err != nil {
		t.Fatal(err)
	}
	store, err := requests.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	ep := core.New(core.Config{Store: store})
	ep.Register(controlAttachment)
	t.Cleanup(func() { _ = ep.Close() })
	request := core.PromptReport{TargetID: "pi:lead", Instance: generation,
		Prompt: core.Prompt{NativeSession: session, Mode: "interactive"}}
	if !ep.NativePromptLocatorValid(request) {
		t.Fatal("locator rejected the valid baseline control")
	}
	request.Prompt.NativeSession = "other-session"
	if ep.NativePromptLocatorValid(request) {
		t.Fatal("locator accepted a request for an old native session")
	}
}
