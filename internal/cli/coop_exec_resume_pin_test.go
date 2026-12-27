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

// Feature lists for fakeResumeCodexForTest, as `codex features list`
// prints them.
const (
	codexDaemonOnFeatures  = `daemon_auto_start stable true\nbedrock_setup_wizard stable false\n`
	codexDaemonOffFeatures = `daemon_auto_start stable false\nbedrock_setup_wizard stable false\n`
	codexBedrockFeatures   = `daemon_auto_start stable true\nbedrock_setup_wizard stable true\n`
)

// fakeResumeCodexForTest is a fake codex with no daemon socket. Its
// features list prints features, or fails when features is "", and its
// login status fails. Its app-server reads tui.resume_cwd as unset, and as
// "current" when its arguments carry that override, as Codex's config/read
// does.
func fakeResumeCodexForTest(t *testing.T, config, launchDir, features string) string {
	t.Helper()
	writeCodexConfigForTest(t, config, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", launchDir))
	answer := func(tui string) string {
		return fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{
			"": `{"id":2,"result":{"data":[{"cwd":"` + launchDir + `","hooks":[]}]}}`,
		}, `{"id":3,"result":{"requirements":null}}`,
			`{"id":4,"result":{"config":{"check_for_update_on_startup":false,"tui":{`+tui+`}},"origins":{"check_for_update_on_startup":{"name":{"type":"sessionFlags"},"version":"sha256:ab"}}}}`)
	}
	unset, current := answer(""), answer(`"resume_cwd":"current"`)
	list := "exit 1"
	if features != "" {
		list = "printf '" + features + "'; exit 0"
	}
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = features ]; then " + list + "; fi\n" +
		"if [ \"$1\" = login ]; then exit 1; fi\n" +
		"for a in \"$@\"; do if [ \"$a\" = 'tui.resume_cwd=\"current\"' ]; then exec '" + current + "' \"$@\"; fi; done\n" +
		"exec '" + unset + "' \"$@\"\n"
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// resumeLaunchForTest runs the resume part of coop exec for a seat whose
// wake owns it: the backend decision, then the resume pin. Every caller
// selects a thread, and for a selected thread coop exec's recorded rule
// (selected && !unresolved && !embeddedOnly) is !embeddedOnly.
// TestCoopExecRunsTheResumeWithItsBackendsPin runs coop exec itself.
func resumeLaunchForTest(t *testing.T, bin string, args []string, wd string) (codexLaunchDecision, []string, string) {
	t.Helper()
	var decision codexLaunchDecision
	var final []string
	_, stderr, err := captureEnvOutput(t, func() error {
		var err error
		if decision, err = decideCodexResumeLaunch(bin, args, []string{"AM_ME=codex", "AM_ROOT=/q"}, wd, coopNamedChoice{}, true); err == nil {
			final = decision.resumeArgs(bin, args, !decision.embeddedOnly)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return decision, final, stderr
}

// A user report: with the daemon feature on and no daemon socket, the
// resume mode was asked of the daemon only, which could not answer. The
// seat then ran its own app-server with no resume pin, and its startup
// hold for the resume directory kept mail waiting for hours. The seat's own
// app-server reads the mode as unset, so the seat gets the current-mode pin
// and no resume directory hold.
func TestCodexResumePinComesFromTheSeatsOwnAppServer(t *testing.T) {
	checkOwnAppServerResumePin(t, codexDaemonOnFeatures)
}

// When no backend can be asked, because the feature list or the login
// status fails, the seat runs its own app-server too, and that app-server
// is asked.
func TestCodexResumePinWhenNoBackendCanBeAsked(t *testing.T) {
	t.Run("feature list fails", func(t *testing.T) { checkOwnAppServerResumePin(t, "") })
	t.Run("login status fails", func(t *testing.T) { checkOwnAppServerResumePin(t, codexBedrockFeatures) })
}

// checkOwnAppServerResumePin checks that a resumed seat with the dialog
// guard on and no daemon answer runs embedded with the current-mode pin
// from its own app-server, and no resume directory hold.
func checkOwnAppServerResumePin(t *testing.T, features string) {
	t.Helper()
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	bin := fakeResumeCodexForTest(t, config, launchDir, features)
	args := []string{"resume", resumePinThread, "--yolo"}
	decision, final, stderr := resumeLaunchForTest(t, bin, args, launchDir)
	if !decision.embeddedOnly || decision.hold && decision.marker.Kind == wakeStartupKindResumeDir {
		t.Fatalf("decision = %+v; want an embedded seat with no resume directory hold", decision)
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
	bin := fakeResumeCodexForTest(t, config, launchDir, codexDaemonOnFeatures)
	args := []string{"resume", resumePinThread}
	decision, final, stderr := resumeLaunchForTest(t, bin, args, launchDir)
	if decision.embeddedOnly || !slices.Equal(final, args) {
		t.Fatalf("decision = %+v, args %q; want a daemon seat with its own args", decision, final)
	}
	if !strings.Contains(stderr, "codex resume: tui.resume_cwd from the Codex daemon is unknown; no pin") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// --profile does not apply to a probe app-server, so no backend can read
// the mode: no pin, and the resume directory hold stays.
func TestCodexResumeWithAProfileStaysUnpinned(t *testing.T) {
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	bin := fakeResumeCodexForTest(t, config, launchDir, codexDaemonOnFeatures)
	args := []string{"--profile", "work", "resume", resumePinThread}
	decision, final, stderr := resumeLaunchForTest(t, bin, args, launchDir)
	if !decision.hold || decision.marker.Kind != wakeStartupKindResumeDir || !slices.Equal(final, args) {
		t.Fatalf("decision = %+v, args %q; want the resume directory hold and the args as given", decision, final)
	}
	if !strings.Contains(stderr, "codex resume: tui.resume_cwd from no backend (none could be asked) is unknown; no pin") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// The stderr line names where the mode came from. With the daemon feature
// off, a seat with a selected thread is still recorded, but its own
// app-server reads the mode, not the daemon. With -C the arguments set the
// mode and no backend is asked.
func TestCodexResumeLineNamesWhereTheModeCameFrom(t *testing.T) {
	for _, tc := range []struct {
		name, features, line string
		cd                   bool
	}{
		{"daemon feature off", codexDaemonOffFeatures, "from this seat's own app-server is unset; pinned -C ", false},
		{"-C in the arguments", codexDaemonOnFeatures, "from the -C/--cd option is current; no pin", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, config, launchDir, _ := newCodexTrustDialogHarness(t)
			bin := fakeResumeCodexForTest(t, config, launchDir, tc.features)
			args := []string{"resume", resumePinThread}
			want := append([]string{"-C", launchDir}, args...)
			if tc.cd {
				args = want
			}
			decision, final, stderr := resumeLaunchForTest(t, bin, args, launchDir)
			if decision.embeddedOnly || !slices.Equal(final, want) {
				t.Fatalf("decision = %+v, args %q; want a recorded seat with %q", decision, final, want)
			}
			if line := "codex resume: tui.resume_cwd " + tc.line; !strings.Contains(stderr, line) {
				t.Fatalf("stderr = %q, want %q", stderr, line)
			}
		})
	}
}

// A fresh launch that naming turns into a resume of the new daemon thread
// read no resume mode, so it gets no pin and no resume line.
func TestCodexFreshNamedLaunchPrintsNoResumeLine(t *testing.T) {
	_, config, launchDir, _ := newCodexTrustDialogHarness(t)
	bin := fakeResumeCodexForTest(t, config, launchDir, codexDaemonOnFeatures)
	named := []string{"resume", resumePinThread, "--yolo"}
	var final []string
	_, stderr, err := captureEnvOutput(t, func() error {
		decision, err := decideCodexResumeLaunch(bin, []string{"--yolo"}, []string{"AM_ME=codex", "AM_ROOT=/q"}, launchDir, coopNamedChoice{}, true)
		final = decision.resumeArgs(bin, named, true)
		return err
	})
	if err != nil || !slices.Equal(final, named) || stderr != "" {
		t.Fatalf("err %v, args %q, stderr %q; want the named args and no resume line", err, final, stderr)
	}
}
