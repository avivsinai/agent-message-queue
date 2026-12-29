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
// login status fails. Its app-server applies the -c values in order, as
// Codex does: tui.resume_cwd="current" makes the mode current, and a later
// tui table replaces the whole table, so the mode is unset again.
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
		"server='" + unset + "'\n" +
		"for a in \"$@\"; do case \"$a\" in 'tui.resume_cwd=\"current\"') server='" + current + "' ;; tui=*) server='" + unset + "' ;; esac; done\n" +
		"exec \"$server\" \"$@\"\n"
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
		{"daemon feature off", codexDaemonOffFeatures, "from this seat's own app-server is unset; pinned -C (launch directory)", false},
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
			// Review finding: PR 3027 review found that the line printed the
			// full launch directory, and such lines get pasted into issues.
			if strings.Contains(stderr, launchDir) {
				t.Fatalf("stderr = %q names the launch directory", stderr)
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

// Review finding: PR 3027 review found a lost hold. With resume options
// AMQ cannot read (an attached -p, or -i), the seat's own app-server was
// asked anyway: it ignored them, read the mode as unset, and the pin
// cleared the resume directory hold. Codex then opened in an untrusted
// directory with no hold. Neither backend can be asked for such options.
// An attached -C is read now; TestCodexResumeWithAttachedCdReadsAsCd
// covers it.
func TestCodexResumeWithOptionsAMQCannotReadKeepsTheHold(t *testing.T) {
	for _, tc := range []struct{ name, features string }{
		{"attached -p", codexDaemonOnFeatures},
		{"-i with the daemon feature off", codexDaemonOffFeatures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, config, launchDir, _ := newCodexProperModeHarness(t)
			bin := fakeResumeCodexForTest(t, config, launchDir, tc.features)
			option := map[string][]string{
				"attached -p":                    {"-pwork"},
				"-i with the daemon feature off": {"-i", "a.png"},
			}[tc.name]
			args := append([]string{"resume", resumePinThread}, option...)
			decision, final, stderr := resumeLaunchForTest(t, bin, args, launchDir)
			if !decision.hold || decision.marker.Kind != wakeStartupKindResumeDir || !slices.Equal(final, args) {
				t.Fatalf("decision = %+v, args %q; want the resume directory hold and the args as given", decision, final)
			}
			if !strings.Contains(stderr, "codex resume: tui.resume_cwd from no backend (none could be asked) is unknown; no pin") {
				t.Fatalf("stderr = %q", stderr)
			}
		})
	}
}

// Review finding on #3080: Codex reads an attached -CDIR as -C DIR, so a
// resume with one runs in that directory with the resume mode current. A
// resume with an attached -C to an untrusted directory gets the decision
// of -C DIR: it keeps the hold, keeps the args and sets no pin.
func TestCodexResumeWithAttachedCdReadsAsCd(t *testing.T) {
	launchFor := func(attached bool) (codexLaunchDecision, []string, []string, string) {
		t.Helper()
		_, config, launchDir, _ := newCodexProperModeHarness(t)
		bin := fakeResumeCodexForTest(t, config, launchDir, codexDaemonOnFeatures)
		option := []string{"-C", t.TempDir()}
		if attached {
			option = []string{"-C" + option[1]}
		}
		args := append([]string{"resume", resumePinThread}, option...)
		decision, final, stderr := resumeLaunchForTest(t, bin, args, launchDir)
		return decision, args, final, stderr
	}
	spaced, _, _, _ := launchFor(false)
	decision, args, final, stderr := launchFor(true)
	if !decision.hold || decision.marker.Kind != spaced.marker.Kind || !slices.Equal(final, args) {
		t.Fatalf("decision = %+v, args %q; want the hold of -C DIR (%s) and the args as given", decision, final, spaced.marker.Kind)
	}
	if !strings.Contains(stderr, "codex resume: tui.resume_cwd from the -C/--cd option is current; no pin") {
		t.Fatalf("stderr = %q", stderr)
	}
}

// Review finding: PR 3027 review found a lost hold. Codex applies -c
// values in order, and a user's -c 'tui={...}' replaces the whole tui
// table, the current-mode pin included. The mode was unset again, so Codex
// could ask which directory to use, but the pin had cleared the resume
// directory hold. A tui table before or after the resume keeps the hold.
func TestCodexResumeWithATuiTableKeepsTheHold(t *testing.T) {
	table := []string{"-c", `tui={theme="x"}`}
	for _, tc := range []struct {
		name, features string
		args           []string
	}{
		{"table before the resume", codexDaemonOnFeatures, append(slices.Clone(table), "resume", resumePinThread)},
		{"table after the resume", codexDaemonOnFeatures, append([]string{"resume", resumePinThread}, table...)},
		{"daemon feature off", codexDaemonOffFeatures, append([]string{"resume", resumePinThread}, table...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, config, launchDir, _ := newCodexProperModeHarness(t)
			bin := fakeResumeCodexForTest(t, config, launchDir, tc.features)
			decision, final, _ := resumeLaunchForTest(t, bin, tc.args, launchDir)
			if !decision.hold || decision.marker.Kind != wakeStartupKindResumeDir {
				t.Fatalf("decision = %+v, args %q; want the resume directory hold", decision, final)
			}
		})
	}
}

// countAppServerStartsForTest wraps the fake codex bin so that each
// app-server start is counted, and so that the app-server exits without an
// answer when answers is false. It returns the wrapper and the count.
func countAppServerStartsForTest(t *testing.T, bin string, answers bool) (string, func() int) {
	t.Helper()
	log := filepath.Join(t.TempDir(), "starts")
	fail := ""
	if !answers {
		fail = "; exit 1"
	}
	script := "#!/bin/sh\nfor a in \"$@\"; do if [ \"$a\" = app-server ]; then echo start >> '" + log + "'" + fail + "; fi; done\nexec '" + bin + "' \"$@\"\n"
	wrapper := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper, func() int {
		raw, err := os.ReadFile(log)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Count(string(raw), "start")
	}
}

// checkAppServerStarts runs a guarded launch with args and checks its hold
// and how many app-servers it starts. answers is whether each app-server
// answers. Each start can wait up to its time limit, so a launch starts no
// more of them than it needs.
func checkAppServerStarts(t *testing.T, args []string, answers, hold bool, want int) {
	t.Helper()
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	bin, starts := countAppServerStartsForTest(t, fakeResumeCodexForTest(t, config, launchDir, codexDaemonOnFeatures), answers)
	decision, _, _ := resumeLaunchForTest(t, bin, args, launchDir)
	if got := starts(); decision.hold != hold || got != want {
		t.Fatalf("decision = %+v, app-server starts %d; want hold %v and %d starts", decision, got, hold, want)
	}
}

// Review finding: PR 3027 review found that a fresh launch started one more
// app-server: its resume mode was "from no backend", so its own app-server
// was asked for it. A fresh guarded launch starts one, for its trust and
// hooks probe.
func TestCodexFreshGuardedLaunchStartsOneAppServer(t *testing.T) {
	checkAppServerStarts(t, []string{"--yolo"}, true, false, 1)
}

// Review finding: PR 3027 review found that the startup check read the
// resume mode again after it was known, a second wait when the app-server
// does not answer. A resume starts its own app-server once for the mode,
// and once more for the probe after the pin only when the mode was read.
// An unknown mode goes straight to the hold.
func TestCodexGuardedResumeReadsItsModeOnce(t *testing.T) {
	t.Run("its own app-server answers", func(t *testing.T) {
		checkAppServerStarts(t, []string{"resume", resumePinThread}, true, false, 2)
	})
	t.Run("its own app-server does not answer", func(t *testing.T) {
		checkAppServerStarts(t, []string{"resume", resumePinThread}, false, true, 1)
	})
}
