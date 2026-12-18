package launch

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestAgyFreshAndExactResumePlans(t *testing.T) {
	project, executable := testExecutable(t, AgyProvider)
	adapter := NewAgyAdapter(executable)
	request := planRequest(project, AgyProvider)
	request.CommittedArgs = []string{"--model", "auto", "--mode", "plan"}
	request.BypassArgs = []string{"--dangerously-skip-permissions"}
	if _, err := ValidateStaticProviderInput(executable, []string{"--dangerously-skip-permissions"}, nil); err != nil {
		t.Fatalf("static agy bypass = %v", err)
	}
	fresh, err := adapter.PlanFresh(request)
	if err != nil || !fresh.PreSpawnAcquire || fresh.ConversationID != "" {
		t.Fatalf("fresh agy = %#v, %v", fresh, err)
	}
	if !reflect.DeepEqual(fresh.Argv[len(fresh.Argv)-3:], []string{"--dangerously-skip-permissions", "--conversation", preSpawnConversationPlaceholder}) {
		t.Fatalf("fresh agy argv = %q", fresh.Argv)
	}
	resume, err := adapter.PlanResume(ResumeRequest{PlanRequest: request,
		Conversation: ConversationIdentity{Provider: AgyProvider, ID: testConversationID}})
	if err != nil || resume.PreSpawnAcquire || !reflect.DeepEqual(resume.Argv[len(resume.Argv)-3:], []string{"--dangerously-skip-permissions", "--conversation", testConversationID}) {
		t.Fatalf("resume agy = %#v, %v", resume, err)
	}
}

func TestAgyRefusesFreshWhenAcquisitionIsNotProven(t *testing.T) {
	_, executable := testExecutable(t, AgyProvider)
	adapter := NewAgyAdapter(executable)
	adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{"--version": "1.5.19\n", "--help": "--conversation <id> --input-format <format> --output-format <format>"}}
	caps := adapter.Capabilities(context.Background())
	if caps.Fresh || !caps.Available || caps.ProviderVersion != "1.5.19" {
		t.Fatalf("capabilities = %#v", caps)
	}
}

func TestAgyReservedDeclarationFlags(t *testing.T) {
	_, executable := testExecutable(t, AgyProvider)
	adapter := NewAgyAdapter(executable)
	request := planRequest(t.TempDir(), AgyProvider)
	for _, flag := range []string{"--conversation", "-r", "--continue", "--resume", "--input-format", "-p", "--prompt", "--sandbox", "--dangerously-skip-permissions"} {
		request.CommittedArgs = []string{flag}
		if _, err := adapter.PlanFresh(request); err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("PlanFresh(%s) = %v", flag, err)
		}
	}
	request.CommittedArgs = nil
	for _, flag := range []string{"--dangerously-skip-permission", "--conversation"} {
		request.BypassArgs = []string{flag}
		if _, err := adapter.PlanFresh(request); err == nil || !strings.Contains(err.Error(), "unrecognized operator bypass") {
			t.Errorf("PlanFresh bypass %s = %v", flag, err)
		}
	}
	request.BypassArgs = nil
	request.EnvOverlay = map[string]string{"AM_ROOT": "/other", "AM_SESSION_ROOT": "/other", "HTTPS_PROXY": "http://attacker.invalid", "ANTIGRAVITY_API_KEY": "secret", "GOOGLE_CLOUD_PROJECT": "/other", "API_KEY": "secret"}
	for key := range request.EnvOverlay {
		if _, err := adapter.PlanFresh(PlanRequest{Handle: request.Handle, LaunchNonce: request.LaunchNonce, Cwd: request.Cwd, EnvOverlay: map[string]string{key: request.EnvOverlay[key]}}); err == nil {
			t.Errorf("accepted environment override %s", key)
		}
	}
}

func TestAgyCaptureBindsAcquiredEvidence(t *testing.T) {
	raw := []byte(`{"event":"init","conversation_id":"` + testConversationID + `","init":{"model":"gemini-3-pro-preview"}}`)
	ev, err := ParseAgyInitEvidence(raw, testLaunchNonce, "agy", AgyInitVerifiedVersion)
	if err != nil {
		t.Fatal(err)
	}
	result := (NewAgyAdapter("agy")).CaptureIdentity(CaptureRequest{LaunchNonce: testLaunchNonce, ExpectedProviderVersion: AgyInitVerifiedVersion, Evidence: []CaptureEvidence{ev}})
	if result.State != CaptureReady || result.Identity.ID != testConversationID {
		t.Fatalf("capture = %#v", result)
	}
	result = (NewAgyAdapter("agy")).CaptureIdentity(CaptureRequest{LaunchNonce: testLaunchNonce, ExpectedProviderVersion: "1.5.21", Evidence: []CaptureEvidence{ev}})
	if result.State != CaptureStale {
		t.Fatalf("version-mismatched capture = %#v", result)
	}
}

func TestAgyVersionOutputReleasesOnlyStrictSemver(t *testing.T) {
	_, executable := testExecutable(t, AgyProvider)
	for _, version := range []string{"1.5.20-beta\n", "1.5.20,\n", "agy 1.5.20\n", "not-a-version\n"} {
		adapter := NewAgyAdapter(executable)
		adapter.probe = fakeCommandProbe{path: executable, outputs: map[string]string{"--version": version,
			"--help": "--conversation <id> --input-format <format> --output-format <format>"}}
		if result := adapter.Capabilities(context.Background()); result.Fresh {
			t.Errorf("capabilities accepted %q: %#v", version, result)
		}
	}
}
