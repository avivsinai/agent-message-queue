//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	remoteadoption "github.com/avivsinai/agent-message-queue/internal/launch/adoption"
)

func TestCoopJoinCapturesNativeAdoptionProof(t *testing.T) {
	clearJoinTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	project, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	if _, err := captureStdout(t, func() error { return runCoopInit([]string{"--agents", "claude", "--no-gitignore"}) }); err != nil {
		t.Fatal(err)
	}
	const nativeID = "48bfed91-48ed-44af-ad2e-cf9b1ce18a87"
	pid := os.Getppid()
	registry := claudeSessionRecord(t, pid, nativeID)
	data, err := json.Marshal(map[string]any{
		"pid": pid, "sessionId": nativeID, "cwd": project, "kind": "interactive",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(registry, data, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envClaudeSession, nativeID)

	// Joining still succeeds if no transcript exists yet. It keeps the
	// binding and says why source evidence could not be recorded.
	_, stderr, err := captureEnvOutput(t, func() error { return runCoopJoin([]string{"--me", "source"}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "native adoption proof was not recorded") {
		t.Fatalf("missing-transcript warning = %q", stderr)
	}
	root := filepath.Join(project, defaultCoopRoot, defaultSessionName)
	binding, err := harnessidentity.ClaudeLookup(nativeID, filepath.Join(home, ".claude"))
	if err != nil || binding.Root != root || binding.Me != "source" {
		t.Fatalf("binding after proof warning = %+v, %v", binding, err)
	}
	proof := filepath.Join(root, "agents", "source", "extensions", "claude-adoption", nativeID+".json")
	if _, err := os.Stat(proof); !os.IsNotExist(err) {
		t.Fatalf("incomplete proof exists: %v", err)
	}

	transcript := filepath.Join(home, ".claude", "projects", joinTestClaudeSlug(project), nativeID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	rows := []map[string]any{
		{"type": "user", "sessionId": nativeID, "uuid": "first-user", "cwd": project, "timestamp": "2026-01-01T00:00:00Z", "message": map[string]any{"content": "history input"}},
		{"type": "assistant", "sessionId": nativeID, "uuid": "first-assistant", "cwd": project, "timestamp": "2026-01-01T00:00:01Z", "message": map[string]any{
			"id": "first-message", "role": "assistant", "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": "secret transcript body"}},
		}},
	}
	var lines string
	for _, row := range rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatal(err)
		}
		lines += string(encoded) + "\n"
	}
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	_, stderr, err = captureEnvOutput(t, func() error { return runCoopJoin([]string{"--me", "source"}) })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stderr, "native adoption proof was not recorded") {
		t.Fatalf("valid source did not record proof: %s", stderr)
	}
	info, err := os.Stat(proof)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("proof permissions: info=%v err=%v", info, err)
	}
	raw, err := os.ReadFile(proof)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("secret transcript")) {
		t.Fatal("proof or CLI output copied transcript text")
	}
	var record map[string]any
	if err := json.Unmarshal(raw, &record); err != nil || record["schema"] != float64(1) || record["conversation_id"] != nativeID {
		t.Fatalf("proof = %v, %v", record, err)
	}
	before, err := os.ReadFile(transcript)
	if err != nil || !bytes.Equal(before, []byte(lines)) {
		t.Fatalf("transcript changed during join: %v", err)
	}

	holder, ok := record["holder"].(map[string]any)
	if !ok {
		t.Fatalf("proof holder = %#v", record["holder"])
	}
	holder["pid"] = 2147483646
	if err := os.Remove(registry); err != nil {
		t.Fatal(err)
	}
	if data, err := json.Marshal(record); err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(proof, data, 0o600); err != nil {
		t.Fatal(err)
	}
	config := map[string]any{
		"schema": 1, "default_session": defaultSessionName,
		"layout": map[string]any{"type": "columns"},
		"agents": []any{map[string]any{
			"handle": "target", "adapter": "claude", "command": []string{"claude"},
			"resume_policy": "resume", "adopt_conversation": nativeID,
		}},
	}
	if err := os.MkdirAll(filepath.Join(project, ".amq"), 0o700); err != nil {
		t.Fatal(err)
	}
	declaration, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	} else if err := os.WriteFile(filepath.Join(project, ".amq", "launch.json"), declaration, 0o600); err != nil {
		t.Fatal(err)
	}
	providerDir := filepath.Join(home, "provider-bin")
	provider := filepath.Join(providerDir, "claude")
	if err := os.MkdirAll(providerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(provider, []byte("#!/bin/sh\nif [ \"$1\" = --version ]; then printf 'claude 2.1.340 (Claude Code)\\n'; fi\nif [ \"$1\" = --help ]; then printf '%s\\n' '--session-id <uuid>' '--resume [value]'; fi\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", providerDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := provisionSelfMailboxInExistingRoot(root, "target"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	cwdID, err := fsq.StableTreeIdentity(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := remoteadoption.NewClaude().InspectNativeConversation(context.Background(), launch.NativeConversationInspection{
		Root: pinned, Handle: "target", Conversation: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: nativeID},
		ProjectRoot: project, Cwd: project, CwdIdentity: cwdID, LaunchNonce: "1766f403-9105-4da2-a56b-7b01eb573582",
	}); err != nil {
		t.Fatalf("direct adoption inspection: %v", err)
	}
	cfg, _, err := loadProjectLaunchConfig()
	if err != nil {
		t.Fatal(err)
	}
	request, err := sessionLaunchRequest(project, defaultSessionName, pinned, cfg)
	if err != nil {
		t.Fatal(err)
	}
	request.DryRun, request.Launcher = true, launch.LauncherCommands
	preview, err := launch.Reconcile(request)
	if err != nil || preview.Reason != "untrusted_config_digest" || preview.SemanticDigest == "" {
		t.Fatalf("prepare exact trust: result=%+v err=%v", preview, err)
	}
	if err := request.TrustStore.Replace(launch.TrustRecord{SemanticDigest: preview.SemanticDigest}); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, err := captureEnvOutput(t, func() error { return runLaunch([]string{"--dry-run", "--json", "--launcher", "commands"}) })
	if err != nil {
		t.Fatalf("adoption dry-run: %v: %s", err, stderr)
	}
	if !strings.Contains(stdout, `"--resume"`) || !strings.Contains(stdout, nativeID) ||
		strings.Contains(stdout, `"--session-id"`) || strings.Contains(stdout+stderr, "secret transcript body") {
		t.Fatalf("dry-run exposed wrong argv or transcript text: %s %s", stdout, stderr)
	}
}

func joinTestClaudeSlug(path string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			return r
		}
		return '-'
	}, path)
}
