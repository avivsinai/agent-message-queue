//go:build !windows

package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestPiApproveOptInEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds and executes the real amq binary")
	}
	binDir := t.TempDir()
	amqBinary := resolveRealAMQBinary(t)
	if filepath.Dir(amqBinary) != binDir {
		if err := os.Symlink(amqBinary, filepath.Join(binDir, "amq")); err != nil {
			t.Fatal(err)
		}
	}
	providerLog := filepath.Join(t.TempDir(), "pi.argv")
	provider := filepath.Join(binDir, "pi")
	providerScript := fmt.Sprintf(`#!/bin/sh
case "$1" in
  --version) echo "1.8.0"; exit 0 ;;
  --help) echo "--session-id <uuid> --approve"; exit 0 ;;
esac
printf '%%s\n' "$@" > %s
`, shellQuoteArg(providerLog))
	if err := os.WriteFile(provider, []byte(providerScript), 0o700); err != nil {
		t.Fatal(err)
	}

	project := t.TempDir()
	canonicalProject, err := filepath.EvalSymlinks(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(canonicalProject, ".agents", "skills"), 0o700); err != nil {
		t.Fatal(err)
	}
	writePublicLaunchProjectConfig(t, canonicalProject, launch.LauncherCommands)
	projectData, err := launch.MarshalProjectConfig(launch.ProjectConfig{
		Schema: launch.ProjectConfigSchema, DefaultSession: "collab", Layout: launch.LayoutIntent{Type: launch.LayoutColumns},
		Agents: []launch.ProjectAgentConfig{{Handle: "coder", Adapter: launch.PiProvider, Command: []string{launch.PiProvider}, ResumePolicy: launch.ResumeEnabled}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(canonicalProject, setupConfigPath), projectData, 0o600); err != nil {
		t.Fatal(err)
	}
	sessionRoot := filepath.Join(canonicalProject, defaultCoopRoot, "collab")
	for _, root := range []string{filepath.Dir(sessionRoot), sessionRoot} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "meta", "config.json"), []byte(`{"version":1,"agents":["coder"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fsq.EnsureAgentDirs(sessionRoot, "coder"); err != nil {
		t.Fatal(err)
	}

	intent := launchapi.LaunchIntentV1{
		IntentVersion: launchapi.IntentVersionV1,
		Participants: []launchapi.ParticipantV1{{
			Handle: "coder", Runnable: true, Executable: provider,
			Cwd:          &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: canonicalProject},
			ResumePolicy: launchapi.ResumePolicyFresh,
			Execution:    &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeEnabled}},
		}},
	}
	intentPath := writeLaunchIntentE2E(t, intent)
	agentDir := filepath.Join(t.TempDir(), "agent")
	env := append(cleanLaunchE2EEnv(),
		"HOME="+t.TempDir(), "XDG_STATE_HOME="+t.TempDir(),
		"PI_CODING_AGENT_DIR="+agentDir,
		"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
	)
	prepare := func(approve bool) launchapi.PrepareResultV1 {
		args := []string{"launch", "--plan", intentPath, "--prepare", "--json", "--launcher", launch.LauncherCommands}
		if approve {
			args = append(args, "--approve-pi")
		}
		stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, canonicalProject, env, args...)
		if exit != ExitActionRequired {
			t.Fatalf("Prepare exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
		}
		var result launchapi.PrepareResultV1
		decodeRealLaunchJSON(t, stdout, &result)
		return result
	}
	plain := prepare(false)
	approved := prepare(true)
	if plain.TrustDigest == approved.TrustDigest {
		t.Fatal("operator opt-in did not change the trusted plan digest")
	}
	request := launchapi.PrepareRequestV1{
		RequestVersion: launchapi.RequestVersionV1,
		Target: launchapi.TargetV1{
			ProjectRoot: canonicalProject, SessionRoot: sessionRoot, Session: "collab",
		},
		Launcher: launch.LauncherCommands, Intent: intent,
	}
	applyPath := writeApplyRequestE2E(t, request, approved)
	stdout, stderr, exit := runRealAMQWithExit(t, amqBinary, canonicalProject, env,
		"launch", "--apply", applyPath, "--approve-pi", "--json")
	if exit != ExitActionRequired {
		t.Fatalf("Apply exit=%d stderr=%s stdout=%s", exit, stderr, stdout)
	}
	var applied launchapi.ApplyResultV1
	decodeRealLaunchJSON(t, stdout, &applied)
	if applied.SubjectDigest != approved.SubjectDigest || applied.TrustDigest != approved.TrustDigest {
		t.Fatalf("Apply digests = %s/%s, prepared = %s/%s", applied.SubjectDigest, applied.TrustDigest, approved.SubjectDigest, approved.TrustDigest)
	}
	if len(applied.Commands) != 1 {
		t.Fatalf("Apply result = %#v; prepared actions = %#v", applied, approved.RequiredActions)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	argv := applied.Commands[0].Argv
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = canonicalProject, env
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		t.Fatalf("managed command failed: %v\n%s", err, output.Bytes())
	}
	waitForPiApprovalWakeExit(t, sessionRoot)
	data, err := os.ReadFile(providerLog)
	if err != nil {
		t.Fatal(err)
	}
	var recorded []string
	for line := range bytes.Lines(data) {
		recorded = append(recorded, string(bytes.TrimSpace(line)))
	}
	if !slices.Contains(recorded, "--approve") || !slices.Contains(recorded, "--session-id") {
		t.Fatalf("fake pi argv = %q", recorded)
	}
	if _, err := os.Stat(filepath.Join(agentDir, "trust.json")); !os.IsNotExist(err) {
		t.Fatalf("launch created pi trust state: %v", err)
	}
}
