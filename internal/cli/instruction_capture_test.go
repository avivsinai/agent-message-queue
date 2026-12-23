package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func TestInstructionRetentionFlagsRejectInvalidValues(t *testing.T) {
	t.Setenv("AM_ME", "")
	cases := []struct {
		name    string
		disable bool
		extra   []string
	}{
		{name: "zero record bound", extra: []string{"--max-records", "0"}},
		{name: "fractional age", extra: []string{"--max-age", "2500ms"}},
		{name: "explicit zero with disable", disable: true, extra: []string{"--max-records", "0"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := fsq.EnsureRootDirs(root); err != nil {
				t.Fatal(err)
			}
			args := []string{"--root", root, "--seat", "lead", "--json"}
			if tc.disable {
				args = append(args, "--disable")
			} else {
				args = append(args, "--enable", "--harness", "claude", "--native-session", "sess-abc", "--target-id", "cc-lead", "--instance", "inst-abc")
			}
			args = append(args, tc.extra...)
			if err := runInstructionConfigure(args); err == nil {
				t.Fatal("invalid retention flags were accepted")
			}
			if _, err := os.Stat(filepath.Join(root, "agents", "lead", "extensions", "instructions", "capture.json")); !os.IsNotExist(err) {
				t.Fatalf("invalid flags changed capture settings: %v", err)
			}
		})
	}
}

func TestInstructionConfigureAcceptsExactPiCapture(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--harness", "pi",
		"--native-session", "2026-12-15T00-00-00-000Z_01234567-0123-0123-0123-0123456789ab", "--target-id", "pi:lead", "--instance", "inst-abc", "--enable", "--json"}); err != nil {
		t.Fatalf("configure exact Pi capture: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "agents", "lead", "extensions", "instructions", "capture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg instruction.CaptureConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.Harness != "pi" || cfg.TargetID != "pi:lead" || cfg.Instance != "inst-abc" {
		t.Fatalf("Pi capture configuration = %#v", cfg)
	}
}

func TestInstructionConfigureWarnsAboutUnreadablePeerCapture(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	peers := []string{"peer", "z-peer"}
	for _, peer := range peers {
		peerDir := filepath.Join(root, "agents", peer, "extensions", "instructions")
		if err := os.MkdirAll(peerDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(peerDir, "capture.json"), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	_, stderr := captureOutput(t, func() error {
		err = runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--harness", "claude",
			"--native-session", "sess-abc", "--target-id", "cc-lead", "--instance", "inst-abc", "--enable", "--json"})
		return err
	})
	if err != nil {
		t.Fatalf("valid enable failed because peer settings are unreadable: %v", err)
	}
	want := "warning: cannot read capture settings for: peer, z-peer\n"
	if stderr != want {
		t.Fatalf("configure warning = %q, want %q", stderr, want)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	deliveryRoot, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = deliveryRoot.Close() }()
	cfg, err := instruction.ReadCaptureConfig(deliveryRoot, "lead")
	if err != nil || !cfg.Enabled {
		t.Fatalf("enabled configuration = %+v, %v", cfg, err)
	}
}

// #2585 review: disable-then-move must remain available to the owner.
func TestInstructionConfigureRefusesDuplicateSeatBinding(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	binding := []string{"--root", root, "--harness", "claude", "--native-session", "sess-abc",
		"--target-id", "cc-lead", "--instance", "inst-abc", "--enable", "--json"}
	args := append([]string{"--seat", "lead"}, binding...)
	if _, _, err := captureEnvOutput(t, func() error { return runInstructionConfigure(args) }); err != nil {
		t.Fatalf("enable lead: %v", err)
	}
	differentInstance := []string{"--root", root, "--harness", "claude", "--native-session", "sess-abc",
		"--target-id", "cc-lead", "--instance", "inst-different", "--enable", "--json"}
	args = append([]string{"--seat", "team-lead"}, differentInstance...)
	_, _, err := captureEnvOutput(t, func() error { return runInstructionConfigure(args) })
	if err == nil || !strings.Contains(err.Error(), `seat "lead"`) {
		t.Fatalf("duplicate configure error = %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "agents", "team-lead", "extensions", "instructions", "capture.json")); !os.IsNotExist(statErr) {
		t.Fatalf("duplicate binding wrote a config: %v", statErr)
	}
	args = append([]string{"--seat", "lead"}, binding...)
	if _, _, err := captureEnvOutput(t, func() error { return runInstructionConfigure(args) }); err != nil {
		t.Fatalf("same-seat idempotent configure: %v", err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--disable", "--json"})
	}); err != nil {
		t.Fatalf("disable before move: %v", err)
	}
	args = append([]string{"--seat", "team-lead"}, binding...)
	if _, _, err := captureEnvOutput(t, func() error { return runInstructionConfigure(args) }); err != nil {
		t.Fatalf("move disabled terminal to another seat: %v", err)
	}
}

func TestLegacyPiCaptureCanBeDisabledMigratedAndCleaned(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "agents", "lead", "extensions", "instructions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "capture.json")
	legacy := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: "lead", RootNamespace: root,
		Harness: "pi", NativeSession: "sess-abc", TargetID: "pi:lead", Instance: "inst-abc", MaxRecords: 2, MaxAgeSeconds: 60}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--root", root, "--history-older-than", "1ns", "--dry-run", "--json"},
		{"--root", root, "--history-older-than", "1ns", "--yes", "--json"},
	} {
		if _, _, err := captureEnvOutput(t, func() error { return runCleanup(args) }); err != nil {
			t.Fatalf("legacy Pi cleanup %v: %v", args, err)
		}
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--disable", "--json"})
	}); err != nil {
		t.Fatalf("disable legacy Pi capture: %v", err)
	}
	if _, _, err := captureEnvOutput(t, func() error {
		return runInstructionConfigure([]string{"--root", root, "--seat", "lead", "--harness", "claude",
			"--native-session", "sess-abc", "--target-id", "cc-lead", "--instance", "inst-abc", "--enable", "--json"})
	}); err != nil {
		t.Fatalf("migrate legacy Pi capture to Claude: %v", err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var migrated instruction.CaptureConfig
	if err := json.Unmarshal(data, &migrated); err != nil {
		t.Fatal(err)
	}
	if !migrated.Enabled || migrated.Harness != "claude" || migrated.TargetID != "cc-lead" {
		t.Fatalf("migrated configuration = %#v", migrated)
	}
}

func TestInstructionCaptureConfigureRoundTrip(t *testing.T) {
	setOptionalEnv(t, envMe, "", false) // An owner configures from an unpinned owner terminal.
	clearInstructionAgentMarkers(t)
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	_, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"configure", "--root", root, "--seat", "lead", "--harness", "claude",
			"--native-session", "sess-abc", "--target-id", "cc-lead", "--instance", "inst-abc",
			"--max-records", "2", "--max-age", "168h", "--enable", "--json"})
	})
	if stderr != "" {
		t.Fatalf("configure stderr = %q", stderr)
	}
	const id = "2026-01-02T03-04-05.006Z_pid123_abcd1234"
	input := instruction.TerminalInput{Harness: "claude", Seat: "lead", NativeSession: "sess-abc",
		TargetID: "cc-lead", Instance: "inst-abc", EventID: id,
		Interactive: true, ObservedAt: time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)}
	input.Words = "exact first line\nwithout a final newline"
	delivery, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := fsq.OpenDeliveryRoot(root, delivery)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pinned.Close() }()
	captured, err := instruction.CaptureTerminal(pinned, input)
	if err != nil {
		t.Fatal(err)
	}
	if !captured.Captured || captured.ID != root+"#"+id || captured.Reason != "" {
		t.Fatalf("capture = %#v", captured)
	}

	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"show", captured.ID, "--root", root, "--json", "--verify-owner"})
	})
	var show struct {
		Record       instruction.Record       `json:"record"`
		Verification instruction.Verification `json:"verification"`
		Permission   string                   `json:"permission_to_execute"`
	}
	if err := json.Unmarshal([]byte(stdout), &show); err != nil {
		t.Fatalf("show output %q, stderr %q: %v", stdout, stderr, err)
	}
	if show.Record.Words != input.Words || !show.Verification.OwnerVerified || show.Permission != "not_granted" || show.Record.Type != "terminal_capture" {
		t.Fatalf("show = %#v", show)
	}
	if show.Record.Kind == "todo" || show.Record.Kind == "decision" {
		t.Fatalf("raw capture became an instruction: %#v", show.Record)
	}

	stdout, stderr = captureOutput(t, func() error {
		return runInstruction([]string{"configure", "--root", root, "--seat", "lead", "--disable", "--json"})
	})
	var disabled struct {
		Configuration instruction.CaptureConfig `json:"configuration"`
	}
	if err := json.Unmarshal([]byte(stdout), &disabled); err != nil {
		t.Fatalf("disable output %q, stderr %q: %v", stdout, stderr, err)
	}
	if disabled.Configuration.Enabled || disabled.Configuration.NativeSession != "sess-abc" {
		t.Fatalf("off switch = %#v", disabled)
	}
	input.EventID = "2026-01-02T03-04-06.006Z_pid123_abcd5678"
	captured, err = instruction.CaptureTerminal(pinned, input)
	if err != nil {
		t.Fatal(err)
	}
	if captured.Captured || captured.Reason != "capture_disabled" {
		t.Fatalf("off capture = %#v", captured)
	}
	if _, err := instruction.Lookup(pinned, "", input.EventID); !errors.Is(err, instruction.ErrNotFound) {
		t.Fatalf("disabled capture still wrote evidence: %v", err)
	}

	// A dry-run history pass plans this old raw capture but leaves every byte.
	recordPath := filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), show.Record.MessageID+".md")
	original, err := os.ReadFile(recordPath)
	if err != nil {
		t.Fatal(err)
	}
	var plan struct {
		Candidates []string `json:"candidates"`
	}
	stdout, _ = captureOutput(t, func() error {
		return runCleanup([]string{"--root", root, "--history-older-than", "1ns", "--dry-run", "--json"})
	})
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil || len(plan.Candidates) == 0 || filepath.Base(plan.Candidates[0]) != show.Record.MessageID+".md" {
		t.Fatalf("dry-run did not plan the raw capture: %s (%v)", stdout, err)
	}
	unchanged, err := os.ReadFile(recordPath)
	if err != nil || !bytes.Equal(original, unchanged) {
		t.Fatalf("dry-run changed raw evidence: %v", err)
	}

	// Owner-input metadata alone is never verification. An invalid proof is
	// protected from both ordinary history deletion and native retention.
	proof := show.Record.Capture.BodySHA256
	if proof == "" || bytes.Count(original, []byte(proof)) != 1 {
		t.Fatal("fixture has no unique source digest")
	}
	changed := bytes.Replace(original, []byte(proof), []byte(instruction.Digest("different words")), 1)
	if err := os.WriteFile(recordPath, changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := instruction.Lookup(pinned, "", show.Record.MessageID); err != nil || got.Verify().OwnerVerified {
		t.Fatalf("tamper fixture unexpectedly verifies: %v, %#v", err, got)
	}
	var verifyErr error
	_, _ = captureOutput(t, func() error {
		verifyErr = runInstruction([]string{"show", "--root", root, show.Record.MessageID, "--json", "--verify-owner"})
		return nil
	})
	if verifyErr == nil || GetExitCode(verifyErr) != ExitActionRequired {
		t.Fatalf("invalid verification exit = %v", verifyErr)
	}
	stdout, _ = captureOutput(t, func() error {
		return runCleanup([]string{"--root", root, "--history-older-than", "1ns", "--yes", "--json"})
	})
	var removed struct {
		Removed int `json:"removed"`
	}
	if err := json.Unmarshal([]byte(stdout), &removed); err != nil || removed.Removed != 0 {
		t.Fatalf("invalid capture was discarded by history cleanup: %s (%v)", stdout, err)
	}
	after, err := os.ReadFile(recordPath)
	if err != nil || !bytes.Equal(changed, after) {
		t.Fatalf("history cleanup changed invalid evidence: %v", err)
	}
}

// Regression for bead agent-message-queue-lyyt and its review: both observed
// incomplete configure invocations must direct the owner to live-tab setup.
func TestInstructionConfigureEnableNamesCaptureSetup(t *testing.T) {
	const setup = "normally run 'amq-remote instruction capture setup --root <root> --seat <seat>' to derive the binding from the live tab"
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{name: "no flags", want: "choose exactly one of --enable or --disable; " + setup},
		{name: "enable without seat", args: []string{"--enable"}, want: "--seat names the exact owner-facing lead and is required; " + setup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := runInstructionConfigure(tc.args)
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("configure %v error = %v, exit = %d", tc.args, err, GetExitCode(err))
			}
			if err.Error() != tc.want {
				t.Fatalf("configure %v error = %q, want %q", tc.args, err, tc.want)
			}
		})
	}
}

// Regression for bead agent-message-queue-9ze1: the configure --harness help
// text named only claude even though the validator accepts pi. Assert the
// exact help line so the test fails on pre-fix code without needing the new
// SupportedCaptureHarnesses symbol (codex review: a bare strings.Contains for
// "pi" also matches "unpinned" and "-ignore-session-pin" on main).
func TestInstructionConfigureHelpListsEverySupportedHarness(t *testing.T) {
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"configure", "--help"})
	})
	combined := stdout + stderr
	const want = "Native harness: claude, pi"
	if !strings.Contains(combined, want) {
		t.Fatalf("instruction configure --help does not contain %q\nstdout=%q\nstderr=%q", want, stdout, stderr)
	}
}
