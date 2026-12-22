//go:build darwin || linux

package adoption

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harnessidentity"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const fixtureNativeID = "11111111-1111-4111-8111-111111111111"
const fixtureOtherID = "33333333-3333-4333-8333-333333333333"
const fixtureNonce = "22222222-2222-4222-8222-222222222222"

type claudeFixture struct {
	owner                        *claudeInspector
	t                            *testing.T
	root                         *fsq.DeliveryRoot
	rootDir, baseRoot            string
	workspace, home, configDir   string
	identity                     harnessidentity.Identity
	holder                       launch.HolderIdentity
	request                      launch.NativeConversationInspection
	registryPath, transcriptPath string
	proofPath                    string
}

func newClaudeFixture(t *testing.T) *claudeFixture {
	t.Helper()
	base := physicalFixtureDir(t, t.TempDir())
	workspace := physicalFixtureDir(t, filepath.Join(base, "workspace"))
	home := physicalFixtureDir(t, filepath.Join(base, "home"))
	configDir := physicalFixtureDir(t, filepath.Join(home, "custom-claude"))
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)
	baseRoot := physicalFixtureDir(t, filepath.Join(base, "queue"))
	rootDir := physicalFixtureDir(t, filepath.Join(baseRoot, "collab"))
	rootID, err := fsq.StableTreeIdentity(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	baseRootID, err := fsq.StableTreeIdentity(baseRoot)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := fsq.SnapshotDeliveryRoot(rootDir)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootDir, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	workspaceID, err := fsq.StableTreeIdentity(workspace)
	if err != nil {
		t.Fatal(err)
	}
	f := &claudeFixture{
		t: t, root: root, rootDir: rootDir, baseRoot: baseRoot, workspace: workspace,
		home: home, configDir: configDir, holder: holder,
		identity:       harnessidentity.Identity{Root: rootDir, BaseRoot: baseRoot, Session: "collab", Me: "source", RootID: rootID, BaseRootID: baseRootID},
		registryPath:   filepath.Join(configDir, "sessions", strconv.Itoa(holder.PID)+".json"),
		transcriptPath: filepath.Join(configDir, "projects", fixtureSlug(workspace), fixtureNativeID+".jsonl"),
		proofPath:      filepath.Join(rootDir, "agents", "source", "extensions", "claude-adoption", fixtureNativeID+".json"),
	}
	f.request = launch.NativeConversationInspection{
		Root: root, Handle: "target", Conversation: launch.ConversationIdentity{Provider: launch.ClaudeProvider, ID: fixtureNativeID},
		ProjectRoot: workspace, Cwd: workspace, CwdIdentity: workspaceID, LaunchNonce: fixtureNonce,
	}
	f.writeRegistry(holder.PID, "interactive", fixtureNativeID)
	f.writeTranscript(fixtureFixtureTranscript(fixtureNativeID))
	if err := RecordClaudeSource(root, f.identity, configDir, fixtureNativeID, holder); err != nil {
		t.Fatalf("record live source: %v", err)
	}
	if info, err := os.Stat(f.proofPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("source proof permissions: info=%v err=%v", info, err)
	}
	return f
}

func physicalFixtureDir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func fixtureSlug(path string) string {
	var b strings.Builder
	for _, r := range path {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return b.String()
}

func fixtureFixtureTranscript(nativeID string) []map[string]any {
	return []map[string]any{
		{"type": "user", "sessionId": nativeID, "uuid": "turn-user", "timestamp": "2026-01-01T00:00:00Z", "message": map[string]any{"content": "history input"}},
		{"type": "assistant", "sessionId": nativeID, "uuid": "turn-assistant", "timestamp": "2026-01-01T00:00:01Z",
			"message": map[string]any{"id": "message-1", "role": "assistant", "stop_reason": "end_turn", "content": []map[string]any{{"type": "text", "text": "history output"}}}},
	}
}

func (f *claudeFixture) writeRegistry(pid int, kind, nativeID string) {
	f.t.Helper()
	writeClaudeFixtureJSON(f.t, f.registryPath, map[string]any{
		"pid": pid, "sessionId": nativeID, "cwd": f.workspace, "kind": kind, "updatedAt": time.Now().UnixMilli(),
	})
}

func (f *claudeFixture) writeTranscript(lines []map[string]any) {
	f.t.Helper()
	for i := range lines {
		if lines[i]["cwd"] == nil {
			lines[i]["cwd"] = f.workspace
		}
	}
	writeClaudeFixtureLines(f.t, f.transcriptPath, lines)
}

func (f *claudeFixture) exitInspector() *claudeInspector {
	inspector := NewClaude().(*claudeInspector)
	inspector.inspectHolder = func(candidate launch.HolderIdentity) (launch.LeaseState, string) {
		if candidate != f.holder {
			return launch.LeaseUnverified, "recorded process identity differs"
		}
		return launch.LeaseStale, "fixture exit"
	}
	return inspector
}

func (f *claudeFixture) loadProof() claudeSourceProof {
	f.t.Helper()
	raw, err := os.ReadFile(f.proofPath)
	if err != nil {
		f.t.Fatal(err)
	}
	var proof claudeSourceProof
	if err := json.Unmarshal(raw, &proof); err != nil {
		f.t.Fatal(err)
	}
	return proof
}

func (f *claudeFixture) writeProofUnder(handle string, proof claudeSourceProof) {
	f.t.Helper()
	if handle != "source" {
		directory, err := openClaudeProofDirectory(f.root, handle, true)
		if err != nil {
			f.t.Fatal(err)
		}
		path := filepath.Join(directory.Base(), fixtureNativeID+".json")
		_ = directory.Close()
		writeClaudeFixtureJSON(f.t, path, proof)
		return
	}
	writeClaudeFixtureJSON(f.t, f.proofPath, proof)
}

func writeClaudeFixtureJSON(t *testing.T, path string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeClaudeFixtureBytes(t, path, append(data, '\n'))
}

func writeClaudeFixtureLines(t *testing.T, path string, values []map[string]any) {
	t.Helper()
	var data bytes.Buffer
	for _, value := range values {
		line, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		data.Write(line)
		data.WriteByte('\n')
	}
	writeClaudeFixtureBytes(t, path, data.Bytes())
}

func writeClaudeFixtureBytes(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeSourceProofAfterExitAndExactResume(t *testing.T) {
	f := newClaudeFixture(t)
	live := NewClaude().(*claudeInspector)
	live.inspectHolder = func(launch.HolderIdentity) (launch.LeaseState, string) { return launch.LeaseValid, "alive" }
	requireClaudeRefusal(t, live.InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
	before, err := os.ReadFile(f.transcriptPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(f.registryPath); err != nil {
		t.Fatal(err)
	}
	if err := f.exitInspector().InspectNativeConversation(context.Background(), f.request); err != nil {
		t.Fatalf("inspect exited source: %v", err)
	}
	after, err := os.ReadFile(f.transcriptPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("source transcript changed during inspection: %v", err)
	}
	raw, err := os.ReadFile(f.proofPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("history input")) || bytes.Contains(raw, []byte("history output")) {
		t.Fatal("source proof contains transcript text")
	}
	provider := filepath.Join(f.home, "bin", launch.ClaudeProvider)
	writeClaudeFixtureBytes(t, provider, []byte("#!/bin/sh\nexit 0\n"))
	if err := os.Chmod(provider, 0o700); err != nil {
		t.Fatal(err)
	}
	plan, err := launch.NewClaudeAdapter(provider).PlanResume(launch.ResumeRequest{
		PlanRequest: launch.PlanRequest{
			Handle: "target", Session: "collab", ProjectRoot: f.workspace, SessionRoot: f.rootDir,
			AMQExecutable: "/usr/bin/true", Cwd: f.workspace, LaunchNonce: fixtureNonce,
			ResumePolicy: launch.ResumeEnabled, EnvOverlay: f.request.EnvOverlay,
		},
		Conversation: f.request.Conversation,
	})
	if err != nil {
		t.Fatalf("plan resume: %v", err)
	}
	if len(plan.Argv) < 3 || plan.Argv[len(plan.Argv)-2] != "--resume" || plan.Argv[len(plan.Argv)-1] != fixtureNativeID {
		t.Fatalf("resume plan = %#v", plan.Argv)
	}
}

func TestClaudeSourceProofRefusals(t *testing.T) {
	tests := []struct {
		name, code string
		mutate     func(*claudeFixture) *claudeInspector
	}{
		{name: "missing proof", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			if err := os.Remove(f.proofPath); err != nil {
				f.t.Fatal(err)
			}
			return f.exitInspector()
		}},
		{name: "original process live", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			inspector := f.exitInspector()
			inspector.inspectHolder = func(launch.HolderIdentity) (launch.LeaseState, string) { return launch.LeaseValid, "alive" }
			return inspector
		}},
		{name: "ambiguous process exit", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			inspector := f.exitInspector()
			inspector.inspectHolder = func(launch.HolderIdentity) (launch.LeaseState, string) { return launch.LeaseUnverified, "uncertain" }
			return inspector
		}},
		{name: "current registry owner", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			f.writeRegistry(f.holder.PID, "interactive", fixtureNativeID)
			return f.exitInspector()
		}},
		{name: "registry kind", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			f.writeRegistry(f.holder.PID, "background", fixtureNativeID)
			return f.exitInspector()
		}},
		{name: "registry pid mismatch", code: launch.NativeAdoptionSourceUnreadable, mutate: func(f *claudeFixture) *claudeInspector {
			writeClaudeFixtureJSON(f.t, f.registryPath, map[string]any{
				"pid": f.holder.PID + 1, "sessionId": fixtureNativeID, "cwd": f.workspace, "kind": "interactive", "updatedAt": time.Now().UnixMilli(),
			})
			return f.exitInspector()
		}},
		{name: "working directory mismatch", code: launch.NativeAdoptionCwdMismatch, mutate: func(f *claudeFixture) *claudeInspector {
			f.request.Cwd = physicalFixtureDir(f.t, f.workspace+"-target")
			var err error
			f.request.CwdIdentity, err = fsq.StableTreeIdentity(f.request.Cwd)
			if err != nil {
				f.t.Fatal(err)
			}
			return f.exitInspector()
		}},
		{name: "config mismatch", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			f.t.Setenv("CLAUDE_CONFIG_DIR", physicalFixtureDir(f.t, f.home+"/other-config"))
			return f.exitInspector()
		}},
		{name: "open final turn", code: launch.NativeAdoptionSourceIncomplete, mutate: func(f *claudeFixture) *claudeInspector {
			lines := fixtureFixtureTranscript(fixtureNativeID)
			lines = append(lines, map[string]any{"type": "user", "sessionId": fixtureNativeID, "uuid": "open-turn", "timestamp": "2026-01-01T00:00:02Z", "message": map[string]any{"content": "unfinished input"}})
			f.writeTranscript(lines)
			return f.exitInspector()
		}},
		{name: "other native session", code: launch.NativeAdoptionSourceUnreadable, mutate: func(f *claudeFixture) *claudeInspector {
			f.writeTranscript(fixtureFixtureTranscript(fixtureOtherID))
			return f.exitInspector()
		}},
		{name: "other seat", code: launch.NativeAdoptionSourceUnreadable, mutate: func(f *claudeFixture) *claudeInspector {
			proof := f.loadProof()
			proof.Identity.Me = "another"
			f.writeProofUnder("source", proof)
			return f.exitInspector()
		}},
		{name: "duplicate source proof", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			proof := f.loadProof()
			proof.Identity.Me = "another"
			f.writeProofUnder("another", proof)
			return f.exitInspector()
		}},
		{name: "other root", code: launch.NativeAdoptionOtherOwner, mutate: func(f *claudeFixture) *claudeInspector {
			proof := f.loadProof()
			other := physicalFixtureDir(f.t, f.baseRoot+"-other")
			proof.Identity.Root = other
			otherID, err := fsq.StableTreeIdentity(other)
			if err != nil {
				f.t.Fatal(err)
			}
			proof.Identity.RootID = otherID
			f.writeProofUnder("source", proof)
			return f.exitInspector()
		}},
		{name: "changed holder identity", code: launch.NativeAdoptionSourceUnverified, mutate: func(f *claudeFixture) *claudeInspector {
			proof := f.loadProof()
			proof.Holder.PID = f.holder.PID + 1
			f.writeProofUnder("source", proof)
			return f.exitInspector()
		}},
		{name: "changed transcript identity", code: launch.NativeAdoptionSourceUnreadable, mutate: func(f *claudeFixture) *claudeInspector {
			lines := fixtureFixtureTranscript(fixtureNativeID)
			replacement := f.transcriptPath + ".replacement"
			writeClaudeFixtureLines(f.t, replacement, lines)
			if err := os.Rename(replacement, f.transcriptPath); err != nil {
				f.t.Fatal(err)
			}
			return f.exitInspector()
		}},
		{name: "transcript symlink", code: launch.NativeAdoptionSourceUnreadable, mutate: func(f *claudeFixture) *claudeInspector {
			alias := filepath.Join(filepath.Dir(f.transcriptPath), "alternate", fixtureNativeID+".jsonl")
			if err := os.MkdirAll(filepath.Dir(alias), 0o700); err != nil {
				f.t.Fatal(err)
			}
			if err := os.Symlink(f.transcriptPath, alias); err != nil {
				f.t.Fatal(err)
			}
			proof := f.loadProof()
			proof.Transcript = alias
			f.writeProofUnder("source", proof)
			return f.exitInspector()
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := newClaudeFixture(t)
			if err := os.Remove(f.registryPath); err != nil {
				t.Fatal(err)
			}
			inspector := test.mutate(f)
			err := inspector.InspectNativeConversation(context.Background(), f.request)
			requireClaudeRefusal(t, err, test.code)
			if err != nil && strings.Contains(err.Error(), "history input") {
				t.Fatal("refusal contains transcript text")
			}
		})
	}
}

func TestClaudeAdoptionRefusesSourceConfigEnvironmentOverrides(t *testing.T) {
	for _, key := range []string{"HOME", "CLAUDE_CONFIG_DIR"} {
		t.Run(key, func(t *testing.T) {
			f := newClaudeFixture(t)
			if err := os.Remove(f.registryPath); err != nil {
				t.Fatal(err)
			}
			f.request.EnvOverlay = map[string]string{key: f.configDir}
			requireClaudeRefusal(t, f.exitInspector().InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnverified)
		})
	}
}

func TestClaudeAdoptionRequiresExactTranscriptName(t *testing.T) {
	f := newClaudeFixture(t)
	if err := os.Remove(f.registryPath); err != nil {
		t.Fatal(err)
	}
	alternate := filepath.Join(filepath.Dir(f.transcriptPath), "other-session.jsonl")
	if err := os.Rename(f.transcriptPath, alternate); err != nil {
		t.Fatal(err)
	}
	proof := f.loadProof()
	proof.Transcript = alternate
	f.writeProofUnder("source", proof)
	requireClaudeRefusal(t, f.exitInspector().InspectNativeConversation(context.Background(), f.request), launch.NativeAdoptionSourceUnreadable)
}
