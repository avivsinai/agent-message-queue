//go:build darwin || linux

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const resumePinThread = "01a165af-5f6d-7270-bb60-671490b46ea1"

// fakeDaemonCodexForTest is a fake codex whose features list names the
// daemon, with no daemon socket. Its app-server reads tui.resume_cwd as
// unset, and as "current" when its arguments carry that override, as
// Codex's config/read does.
func fakeDaemonCodexForTest(t *testing.T, config, launchDir string) string {
	t.Helper()
	writeCodexConfigForTest(t, config, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", launchDir))
	answer := func(tui string) string {
		return fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{
			"": `{"id":2,"result":{"data":[{"cwd":"` + launchDir + `","hooks":[]}]}}`,
		}, `{"id":3,"result":{"requirements":null}}`,
			`{"id":4,"result":{"config":{"check_for_update_on_startup":false,"tui":{`+tui+`}},"origins":{"check_for_update_on_startup":{"name":{"type":"sessionFlags"},"version":"sha256:ab"}}}}`)
	}
	unset, current := answer(""), answer(`"resume_cwd":"current"`)
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = features ]; then printf 'daemon_auto_start stable true\\nbedrock_setup_wizard stable false\\n'; exit 0; fi\n" +
		"for a in \"$@\"; do if [ \"$a\" = 'tui.resume_cwd=\"current\"' ]; then exec '" + current + "' \"$@\"; fi; done\n" +
		"exec '" + unset + "' \"$@\"\n"
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// resumeLaunchForTest runs the resume part of coop exec for a seat whose
// wake owns it: the backend decision, then the resume pin.
func resumeLaunchForTest(t *testing.T, bin string, args []string, wd string) (codexLaunchDecision, []string, bool, string) {
	t.Helper()
	var decision codexLaunchDecision
	var final []string
	var recorded bool
	_, stderr := captureOutput(t, func() error {
		var err error
		if decision, err = decideCodexResumeLaunch(bin, args, []string{"AM_ME=codex", "AM_ROOT=/q"}, wd, coopNamedChoice{}, true); err != nil {
			t.Fatal(err)
		}
		final, recorded = decision.resumeArgs(bin, args, false)
		return nil
	})
	return decision, final, recorded, stderr
}

// A user report: with the daemon feature on and no daemon socket, the
// resume mode was asked of the daemon only, which could not answer. The
// seat then ran its own app-server with no resume pin, and its startup
// hold for the resume directory kept mail waiting for hours. The seat's own
// app-server reads the mode as unset, so the seat gets the current-mode pin
// and no resume directory hold.
func TestCodexResumePinComesFromTheSeatsOwnAppServer(t *testing.T) {
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	bin := fakeDaemonCodexForTest(t, config, launchDir)
	args := []string{"resume", resumePinThread, "--yolo"}
	decision, final, recorded, stderr := resumeLaunchForTest(t, bin, args, launchDir)
	if !decision.embeddedOnly || recorded || decision.hold && decision.marker.Kind == wakeStartupKindResumeDir {
		t.Fatalf("decision = %+v, recorded %v; want an embedded seat with no resume directory hold", decision, recorded)
	}
	if want := append([]string{"-c", `tui.resume_cwd="current"`}, args...); !slices.Equal(final, want) {
		t.Fatalf("resume args = %q, want %q", final, want)
	}
	if !strings.Contains(stderr, `codex resume: tui.resume_cwd from this seat's own app-server is unset; pinned -c tui.resume_cwd="current"`) {
		t.Fatalf("stderr = %q", stderr)
	}
}

// A seat that stays on the daemon pins only from the daemon's answer. Here
// the daemon cannot answer, so the args stay as given: an answer from an
// app-server the seat does not run on would pin a mode the daemon never
// read.
func TestCodexDaemonSeatWithNoDaemonAnswerKeepsItsArgs(t *testing.T) {
	_, config, launchDir, _ := newCodexTrustDialogHarness(t)
	bin := fakeDaemonCodexForTest(t, config, launchDir)
	args := []string{"resume", resumePinThread}
	decision, final, recorded, stderr := resumeLaunchForTest(t, bin, args, launchDir)
	if decision.embeddedOnly || !recorded || !slices.Equal(final, args) {
		t.Fatalf("decision = %+v, recorded %v, args %q; want a daemon seat with its own args", decision, recorded, final)
	}
	if !strings.Contains(stderr, "codex resume: tui.resume_cwd from the Codex daemon is unknown; no pin") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// --profile does not apply to a probe app-server, so neither backend can
// read the mode: no pin, and the resume directory hold stays.
func TestCodexResumeWithAProfileStaysUnpinned(t *testing.T) {
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	bin := fakeDaemonCodexForTest(t, config, launchDir)
	args := []string{"--profile", "work", "resume", resumePinThread}
	decision, final, _, stderr := resumeLaunchForTest(t, bin, args, launchDir)
	if !decision.hold || decision.marker.Kind != wakeStartupKindResumeDir || !slices.Equal(final, args) {
		t.Fatalf("decision = %+v, args %q; want the resume directory hold and the args as given", decision, final)
	}
	if !strings.Contains(stderr, "codex resume: tui.resume_cwd from this seat's own app-server is unknown; no pin") {
		t.Fatalf("stderr = %q", stderr)
	}
}
