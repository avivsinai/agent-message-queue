package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
)

func openSeatCaptureRoot(t testing.TB, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func lookupSeatCapture(t *testing.T, path, seat, eventID string) instruction.Record {
	t.Helper()
	root := openSeatCaptureRoot(t, path)
	defer func() { _ = root.Close() }()
	record, err := instruction.Lookup(root, "", eventID)
	if err != nil {
		t.Fatal(err)
	}
	if record.Capture == nil || record.Capture.Source.Seat != seat {
		t.Fatalf("capture source = %#v, want seat %s", record.Capture, seat)
	}
	return record
}

func writeSeatCaptureConfig(t testing.TB, path, seat, native, target, instance string) {
	t.Helper()
	if err := fsq.EnsureAgentDirs(path, seat); err != nil {
		t.Fatal(err)
	}
	root := openSeatCaptureRoot(t, path)
	defer func() { _ = root.Close() }()
	if err := instruction.WriteCaptureConfig(root, instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true,
		Seat: seat, RootNamespace: path, Harness: "claude", NativeSession: native, TargetID: target,
		Instance: instance, MaxRecords: 16, MaxAgeSeconds: 3600}); err != nil {
		t.Fatal(err)
	}
}

func setSeatCaptureEnabled(t *testing.T, path, seat string, enabled bool) {
	t.Helper()
	root := openSeatCaptureRoot(t, path)
	defer func() { _ = root.Close() }()
	cfg, err := instruction.ReadCaptureConfig(root, seat)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Enabled = enabled
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureSelectsEnabledMatchingSeat(t *testing.T) {
	path := t.TempDir()
	writeSeatCaptureConfig(t, path, "lead", "native-lead", "cc-lead", "instance-lead")
	writeSeatCaptureConfig(t, path, "team-lead", "native-team", "cc-team", "instance-team")
	capture := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &bytes.Buffer{})
	for i, tc := range []struct {
		seat, native, target, instance string
	}{
		{seat: "lead", native: "native-lead", target: "cc-lead", instance: "instance-lead"},
		{seat: "team-lead", native: "native-team", target: "cc-team", instance: "instance-team"},
	} {
		words := "owner words for " + tc.seat
		reply := capture(ipc.PromptRequest{TargetID: tc.target, Instance: tc.instance, NativeSession: tc.native,
			Mode: "default", Words: words, EventID: fmt.Sprintf("select-seat-%d", i),
			ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(words)})
		if reply.CaptureStatus != "saved" {
			t.Fatalf("capture for %s = %#v", tc.seat, reply)
		}
		record := lookupSeatCapture(t, path, tc.seat, fmt.Sprintf("select-seat-%d", i))
		if record.Words != words || record.Capture.Source.TargetID != tc.target || record.Capture.Source.Instance != tc.instance {
			t.Fatalf("record for %s = %#v", tc.seat, record)
		}
	}
}

func TestCaptureIgnoresDisabledAndNonmatchingConfigs(t *testing.T) {
	path := t.TempDir()
	writeSeatCaptureConfig(t, path, "lead", "native-lead", "cc-lead", "instance-lead")
	writeSeatCaptureConfig(t, path, "team-lead", "native-team", "cc-team", "instance-team")
	setSeatCaptureEnabled(t, path, "lead", false)
	var warnings bytes.Buffer
	capture := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &warnings)
	words := "disabled exact binding must not capture"
	reply := capture(ipc.PromptRequest{TargetID: "cc-lead", Instance: "instance-lead", NativeSession: "native-lead",
		Words: words, EventID: "disabled-seat", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)})
	if reply.CaptureStatus != "refused" {
		t.Fatalf("disabled capture = %#v", reply)
	}
	root := openSeatCaptureRoot(t, path)
	defer func() { _ = root.Close() }()
	if _, err := instruction.Lookup(root, "", "disabled-seat"); err == nil {
		t.Fatal("disabled seat captured evidence")
	}
}

func writeRawDuplicateSeatConfig(t *testing.T, path, seat string) {
	t.Helper()
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: seat,
		RootNamespace: path, Harness: "claude", NativeSession: "native", TargetID: "cc-lead",
		Instance: "instance", MaxRecords: 16, MaxAgeSeconds: 3600}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(path, "agents", seat, "extensions", "instructions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "capture.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureRejectsDuplicateSeatBindingThroughProbe(t *testing.T) {
	path := t.TempDir()
	writeSeatCaptureConfig(t, path, "lead", "native", "cc-lead", "instance")
	writeRawDuplicateSeatConfig(t, path, "team-lead")
	var warnings bytes.Buffer
	warningSet := captureWarnings(nil)
	probe := ownerCaptureBinding(func(core.PromptReport) bool { return true }, path, &warnings, warningSet)
	capture := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &warnings, warningSet)
	req := ipc.PromptRequest{TargetID: "cc-lead", Instance: "instance", NativeSession: "native", Words: "duplicate",
		EventID: "duplicate-seat", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest("duplicate")}
	for i := 0; i < 2; i++ {
		if probe(req) {
			t.Fatal("ambiguous binding probe succeeded")
		}
	}
	if got := strings.Count(warnings.String(), "ambiguous owner capture binding for seats lead and team-lead"); got != 1 {
		t.Fatalf("probe ambiguity warnings=%d, want one: %s", got, warnings.String())
	}
	if reply := capture(req); reply.CaptureStatus != "refused" {
		t.Fatalf("ambiguous capture = %#v", reply)
	}
	if got := strings.Count(warnings.String(), "ambiguous owner capture binding for seats lead and team-lead"); got != 1 {
		t.Fatalf("ambiguity warnings=%d, want one: %s", got, warnings.String())
	}
	root := openSeatCaptureRoot(t, path)
	defer func() { _ = root.Close() }()
	for _, seat := range []string{"lead", "team-lead"} {
		if _, err := instruction.Lookup(root, "", "duplicate-seat"); err == nil {
			t.Fatalf("ambiguous seat %s captured evidence", seat)
		}
	}
}

// #2585 review F3: a recovered malformed seat must report a later recurrence.
func TestCaptureMalformedConfigIsLocalToSeatAndLoggedOnce(t *testing.T) {
	path := t.TempDir()
	writeSeatCaptureConfig(t, path, "lead", "native", "cc-lead", "instance")
	badDir := filepath.Join(path, "agents", "zz-broken", "extensions", "instructions")
	if err := os.MkdirAll(badDir, 0o700); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(badDir, "capture.json")
	if err := os.WriteFile(badPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var warnings bytes.Buffer
	warningSet := captureWarnings(nil)
	probe := ownerCaptureBinding(func(core.PromptReport) bool { return true }, path, &warnings, warningSet)
	capture := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, &warnings, warningSet)
	words := "good seat survives malformed peer"
	req := ipc.PromptRequest{TargetID: "cc-lead", Instance: "instance", NativeSession: "native", Words: words,
		EventID: "malformed-seat", ObservedAt: time.Now().UTC().Format(time.RFC3339Nano),
		SourceBodySHA256: instruction.Digest(words)}
	for i := 0; i < 2; i++ {
		if !probe(req) {
			t.Fatal("malformed peer blocked a valid binding")
		}
	}
	if reply := capture(req); reply.CaptureStatus != "saved" {
		t.Fatalf("capture = %#v; log=%s", reply, warnings.String())
	}
	if got := strings.Count(warnings.String(), "capture settings for zz-broken"); got != 1 {
		t.Fatalf("malformed warnings=%d, want one: %s", got, warnings.String())
	}
	if err := os.Remove(badPath); err != nil {
		t.Fatal(err)
	}
	if !probe(req) {
		t.Fatal("valid binding failed after the malformed peer recovered")
	}
	if err := os.WriteFile(badPath, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if !probe(req) {
			t.Fatal("malformed peer recurrence blocked a valid binding")
		}
	}
	if got := strings.Count(warnings.String(), "capture settings for zz-broken"); got != 2 {
		t.Fatalf("malformed warnings after recovery=%d, want two: %s", got, warnings.String())
	}
}

func TestCaptureNewSeatWorksWithoutRestart(t *testing.T) {
	path := t.TempDir()
	writeSeatCaptureConfig(t, path, "lead", "native-lead", "cc-lead", "instance-lead")
	probe := ownerCaptureBinding(func(core.PromptReport) bool { return true }, path, &bytes.Buffer{})
	if !probe(ipc.PromptRequest{TargetID: "cc-lead", Instance: "instance-lead", NativeSession: "native-lead"}) {
		t.Fatal("initial seat was not enabled")
	}
	writeSeatCaptureConfig(t, path, "team-lead", "native-team", "cc-team", "instance-team")
	if !probe(ipc.PromptRequest{TargetID: "cc-team", Instance: "instance-team", NativeSession: "native-team"}) {
		t.Fatal("new seat configuration required an endpoint restart")
	}
}

func TestCaptureSeatScanIsBounded(t *testing.T) {
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 513; i++ {
		if err := os.Mkdir(filepath.Join(path, "agents", fmt.Sprintf("seat-%03d", i)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var warnings bytes.Buffer
	probe := ownerCaptureBinding(func(core.PromptReport) bool { return true }, path, &warnings)
	if probe(ipc.PromptRequest{TargetID: "cc-lead", Instance: "instance", NativeSession: "native"}) {
		t.Fatal("oversized scan succeeded")
	}
	if !strings.Contains(warnings.String(), "capture seat scan exceeds 512 entries") {
		t.Fatalf("missing bounded-scan reason: %s", warnings.String())
	}
}

func BenchmarkCaptureConfigScan200Seats(b *testing.B) {
	path := b.TempDir()
	for i := 0; i < 200; i++ {
		writeSeatCaptureConfig(b, path, fmt.Sprintf("seat-%03d", i), fmt.Sprintf("native-%03d", i),
			fmt.Sprintf("target-%03d", i), fmt.Sprintf("instance-%03d", i))
	}
	root := openSeatCaptureRoot(b, path)
	defer func() { _ = root.Close() }()
	req := ipc.PromptRequest{TargetID: "target-199", Instance: "instance-199", NativeSession: "native-199"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, matched, err := matchCaptureConfig(root, req, nil); err != nil || !matched {
			b.Fatalf("matched=%v err=%v", matched, err)
		}
	}
}
