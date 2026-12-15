package main

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
)

func writeSeatCaptureConfig(t *testing.T, root *fsq.DeliveryRoot, rootPath, seat, nativeSession string) instruction.CaptureConfig {
	t.Helper()
	cfg := instruction.CaptureConfig{Schema: instruction.CaptureSchema, Enabled: true, Seat: seat,
		RootNamespace: rootPath, Harness: "claude", NativeSession: nativeSession,
		TargetID: "target-" + seat, Instance: "instance-" + seat,
		MaxRecords: instruction.DefaultMaxRecords, MaxAgeSeconds: int64(instruction.DefaultMaxAge / time.Second)}
	if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func captureSeatRequest(cfg instruction.CaptureConfig, eventID, words string) ipc.PromptRequest {
	return ipc.PromptRequest{Harness: cfg.Harness, TargetID: cfg.TargetID, Instance: cfg.Instance,
		NativeSession: cfg.NativeSession, Mode: "default", Words: words, EventID: eventID,
		ObservedAt: time.Now().UTC().Format(time.RFC3339Nano), SourceBodySHA256: instruction.Digest(words)}
}

func openCaptureSeatRoot(t *testing.T) (string, *fsq.DeliveryRoot) {
	t.Helper()
	path := t.TempDir()
	if err := fsq.EnsureRootDirs(path); err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return path, root
}

func TestCaptureUsesConfiguredSeatWhenEndpointIsRemote(t *testing.T) {
	for _, seat := range []string{"lead", "team-lead"} {
		t.Run(seat, func(t *testing.T) {
			path, root := openCaptureSeatRoot(t)
			cfg := writeSeatCaptureConfig(t, root, path, seat, "session-"+seat)
			req := captureSeatRequest(cfg, "event-remote-"+seat, "owner words for "+seat)
			var warnings bytes.Buffer
			reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, []string{seat}, &warnings)(req)
			if reply.CaptureStatus != "saved" {
				t.Fatalf("capture status = %q, warnings = %q", reply.CaptureStatus, warnings.String())
			}
			record, err := instruction.Lookup(root, "", req.EventID)
			if err != nil {
				t.Fatal(err)
			}
			if record.Capture == nil || record.Capture.Source.Seat != seat || record.Words != req.Words {
				t.Fatalf("captured record = %#v", record)
			}
		})
	}
}

func TestCaptureSelectsAmongAllowedSeats(t *testing.T) {
	path, root := openCaptureSeatRoot(t)
	writeSeatCaptureConfig(t, root, path, "lead", "lead-session")
	team := writeSeatCaptureConfig(t, root, path, "team-lead", "team-session")
	req := captureSeatRequest(team, "event-two-seats", "team owner words")
	var warnings bytes.Buffer
	reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, []string{"lead", "team-lead"}, &warnings)(req)
	if reply.CaptureStatus != "saved" {
		t.Fatalf("capture status = %q, warnings = %q", reply.CaptureStatus, warnings.String())
	}
	record, err := instruction.Lookup(root, "", req.EventID)
	if err != nil || record.Capture.Source.Seat != "team-lead" {
		t.Fatalf("two-seat record = %#v, err = %v", record, err)
	}
}

func TestCaptureIgnoresUnlistedSeatWithMatchingBinding(t *testing.T) {
	for _, tc := range []struct {
		name           string
		leadConfigured bool
	}{{name: "without_lead_config"}, {name: "with_lead_config", leadConfigured: true}} {
		t.Run(tc.name, func(t *testing.T) {
			leadConfigured := tc.leadConfigured
			path, root := openCaptureSeatRoot(t)
			cfg := writeSeatCaptureConfig(t, root, path, "attacker-seat", "shared-session")
			if leadConfigured {
				cfg.Seat = "lead"
				if err := instruction.WriteCaptureConfig(root, cfg); err != nil {
					t.Fatal(err)
				}
			}
			req := captureSeatRequest(cfg, "event-unlisted-seat", "owner attribution stays listed")
			var warnings bytes.Buffer
			reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, []string{"lead"}, &warnings)(req)
			record, err := instruction.Lookup(root, "", req.EventID)
			if !leadConfigured {
				if reply.CaptureStatus != "refused" || err == nil {
					t.Fatalf("unlisted seat captured: reply = %#v, record = %#v, err = %v", reply, record, err)
				}
				return
			}
			if reply.CaptureStatus != "saved" || err != nil || record.Capture.Source.Seat != "lead" {
				t.Fatalf("listed lead capture was affected: reply = %#v, record = %#v, err = %v", reply, record, err)
			}
		})
	}
}

func TestCaptureMalformedConfigIsLocalToSeat(t *testing.T) {
	for _, tc := range []struct {
		name   string
		listed bool
	}{{name: "unlisted"}, {name: "listed", listed: true}} {
		t.Run(tc.name, func(t *testing.T) {
			listed := tc.listed
			path, root := openCaptureSeatRoot(t)
			cfg := writeSeatCaptureConfig(t, root, path, "lead", "lead-session")
			dir := filepath.Join(path, "agents", "team-lead", "extensions", "instructions")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "capture.json"), []byte("not json"), 0o600); err != nil {
				t.Fatal(err)
			}
			seats := []string{"lead"}
			if listed {
				seats = append(seats, "team-lead")
			}
			req := captureSeatRequest(cfg, "event-malformed-config", "valid lead capture survives")
			var warnings bytes.Buffer
			reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, seats, &warnings)(req)
			if reply.CaptureStatus != "saved" {
				t.Fatalf("capture status = %q, warnings = %q", reply.CaptureStatus, warnings.String())
			}
			if listed && !bytes.Contains(warnings.Bytes(), []byte("team-lead")) {
				t.Fatalf("listed malformed seat emitted no seat warning: %q", warnings.String())
			}
			if !listed && bytes.Contains(warnings.Bytes(), []byte("capture settings")) {
				t.Fatalf("unlisted malformed seat was read: %q", warnings.String())
			}
		})
	}
}

func TestResolveCaptureSeats(t *testing.T) {
	got, err := resolveCaptureSeats(nil, "user")
	if err != nil || !reflect.DeepEqual(got, []string{"user"}) {
		t.Fatalf("default reserved endpoint seat = %v, %v", got, err)
	}
	got, err = resolveCaptureSeats(nil, "remote")
	if err != nil || !reflect.DeepEqual(got, []string{"remote"}) {
		t.Fatalf("default seats = %v, %v", got, err)
	}
	got, err = resolveCaptureSeats([]string{"team-lead", "lead,team-lead"}, "remote")
	if err != nil || !reflect.DeepEqual(got, []string{"lead", "team-lead"}) {
		t.Fatalf("expanded seats = %v, %v", got, err)
	}
	if _, err := resolveCaptureSeats([]string{"user"}, "remote"); err == nil {
		t.Fatal("reserved owner handle became a capture candidate")
	}
	if _, err := resolveCaptureSeats([]string{""}, "remote"); err == nil {
		t.Fatal("empty capture seat silently selected the endpoint handle")
	}
	if _, err := resolveCaptureSeats([]string{"Lead"}, "remote"); err == nil {
		t.Fatal("noncanonical explicit capture seat was accepted")
	}
}

func TestCaptureRejectsDuplicateSeatBinding(t *testing.T) {
	path, root := openCaptureSeatRoot(t)
	lead := writeSeatCaptureConfig(t, root, path, "lead", "shared-session")
	team := writeSeatCaptureConfig(t, root, path, "team-lead", "shared-session")
	team.TargetID, team.Instance = lead.TargetID, lead.Instance
	if err := instruction.WriteCaptureConfig(root, team); err != nil {
		t.Fatal(err)
	}
	req := captureSeatRequest(lead, "event-duplicate-seat", "must not be attributed")
	var warnings bytes.Buffer
	reply := captureOwnerPrompt(func(core.PromptReport) bool { return true }, path, []string{"lead", "team-lead"}, &warnings)(req)
	if reply.CaptureStatus != "refused" {
		t.Fatalf("duplicate binding capture status = %q", reply.CaptureStatus)
	}
	if _, err := instruction.Lookup(root, "", req.EventID); err == nil {
		t.Fatal("duplicate seat binding produced owner evidence")
	}
	if !bytes.Contains(warnings.Bytes(), []byte("ambiguous")) {
		t.Fatalf("duplicate binding warning = %q", warnings.String())
	}
}
