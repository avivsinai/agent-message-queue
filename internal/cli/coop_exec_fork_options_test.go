//go:build darwin || linux

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/creack/pty"
)

const forkTestThread = "01a165af-5f6d-7270-bb60-671490b46ea1"

// fakeForkCodexForTest is a fake codex whose app-server reads
// tui.resume_cwd as unset, and as "current" when its arguments carry that
// override, as Codex's config/read does.
func fakeForkCodexForTest(t *testing.T, config, launchDir string) string {
	t.Helper()
	writeCodexConfigForTest(t, config, fmt.Sprintf("[projects.%q]\ntrust_level = \"trusted\"\n", launchDir))
	answer := func(tui string) string {
		return fakeCodexForTest(t, filepath.Dir(config), "0.164.0", map[string]string{
			"": `{"id":2,"result":{"data":[{"cwd":"` + launchDir + `","hooks":[]}]}}`,
		}, `{"id":3,"result":{"requirements":null}}`,
			`{"id":4,"result":{"config":{"check_for_update_on_startup":false,"tui":{`+tui+`}}}}`)
	}
	unset, current := answer(""), answer(`"resume_cwd":"current"`)
	script := "#!/bin/sh\n" +
		"for a in \"$@\"; do if [ \"$a\" = 'tui.resume_cwd=\"current\"' ]; then exec '" + current + "' \"$@\"; fi; done\n" +
		"exec '" + unset + "' \"$@\"\n"
	bin := filepath.Join(t.TempDir(), "codex")
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

// forkLaunchForTest runs amq coop exec --no-wake with codex fork <id> and
// options, up to the exec, with the dialog guard on and only the launch
// directory trusted. It then runs the startup check on the arguments coop
// exec would run. It returns the fork arguments, the command coop exec
// would run, the kind of the Startup hold, and whether a hold exists.
func forkLaunchForTest(t *testing.T, options func(otherDir string) []string) (args []string, command, hold string, held bool) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	setCodexTerminalForTest(t, "xterm-256color")
	master, terminal, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	stdin, stdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = terminal, terminal
	t.Cleanup(func() {
		os.Stdin, os.Stdout = stdin, stdout
		_ = terminal.Close()
		_ = master.Close()
	})
	h, config, launchDir, marker := newCodexProperModeHarness(t)
	bin := fakeForkCodexForTest(t, config, launchDir)
	sentinel := errors.New("exec sentinel")
	oldExec := coopExecProcess
	t.Cleanup(func() { coopExecProcess = oldExec })
	var argv []string
	coopExecProcess = func(_ string, args []string, _ []string) error {
		argv = args
		return sentinel
	}
	args = append([]string{"fork", forkTestThread}, options(t.TempDir())...)
	if err := runCoopExec(append([]string{"--root", h.root, "--me", "codex", "--no-wake", "--named=false", bin, "--"}, args...)); !errors.Is(err, sentinel) || len(argv) == 0 {
		t.Fatalf("coop exec error = %v, argv %q; want the exec sentinel", err, argv)
	}
	if err := syncStartupDialogMarker(h.root, "codex", bin, argv[1:], false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return args, strings.Join(argv, " "), "", false
	}
	var got wakeDialogMarker
	if err == nil {
		err = json.Unmarshal(raw, &got)
	}
	if err != nil {
		t.Fatalf("Startup marker %q: %v", raw, err)
	}
	return args, strings.Join(argv, " "), got.Kind, true
}

// checkForkLaunch checks the launch of codex fork <id> with options. A
// pinned fork gets the current-mode pin and no resume directory hold; any
// other fork keeps its arguments and that hold.
func checkForkLaunch(t *testing.T, options func(otherDir string) []string, pinned bool) {
	t.Helper()
	args, command, hold, held := forkLaunchForTest(t, options)
	if strings.Contains(command, ` -c tui.resume_cwd="current" `) != pinned || !strings.HasSuffix(command, " "+strings.Join(args, " ")) {
		t.Fatalf("command = %q; want the pin %v and the fork arguments as given", command, pinned)
	}
	if resumeDirHold := held && hold == wakeStartupKindResumeDir; resumeDirHold == pinned {
		t.Fatalf("Startup hold %q, present %v; want a resume directory hold %v", hold, held, !pinned)
	}
}

// A fork with an option after fork that AMQ cannot read (an attached -p,
// or an option AMQ does not know) keeps its arguments and the resume
// directory hold, as such a resume does. A probe does not take such an
// option, so it cannot say in which directory Codex opens. An attached -C
// reads as -C DIR; TestCodexForkWithAttachedCdReadsAsCd covers it.
func TestCodexForkWithOptionsAMQCannotReadKeepsTheHold(t *testing.T) {
	for name, options := range map[string]func(string) []string{
		"attached -p":                 func(string) []string { return []string{"-pwork"} },
		"an option AMQ does not know": func(string) []string { return []string{"--worktree"} },
	} {
		t.Run(name, func(t *testing.T) { checkForkLaunch(t, options, false) })
	}
}

// Review finding on #3080: Codex reads an attached -CDIR as -C DIR, so a
// fork with one opens in DIR with the resume mode current and asks no
// directory question. The fork gets the decision of -C DIR, also after
// options AMQ reads: the same hold, its arguments as given and no pin.
func TestCodexForkWithAttachedCdReadsAsCd(t *testing.T) {
	_, _, spaced, spacedHeld := forkLaunchForTest(t, func(u string) []string { return []string{"-C", u} })
	if !spacedHeld || spaced == wakeStartupKindResumeDir {
		t.Fatalf("-C DIR hold %q, present %v; want the hold of a directory that is not trusted", spaced, spacedHeld)
	}
	for name, before := range map[string][]string{
		"attached -C to another directory":    nil,
		"a value option, then an attached -C": {"-m", "x"},
		// Review finding on #3082: -i reads its files, so an attached -C
		// after them is still read as -C.
		"-i with a file, then an attached -C": {"-i", "a.png"},
	} {
		t.Run(name, func(t *testing.T) {
			args, command, hold, held := forkLaunchForTest(t, func(u string) []string { return append(slices.Clone(before), "-C"+u) })
			if held != spacedHeld || hold != spaced || strings.Contains(command, "tui.resume_cwd") || !strings.HasSuffix(command, " "+strings.Join(args, " ")) {
				t.Fatalf("hold %q, present %v, command %q; want the hold of -C DIR (%q), the fork arguments as given and no pin", hold, held, command, spaced)
			}
		})
	}
}

// A fork whose options AMQ reads still gets the pin: its own --all, a flag
// and a value option, or an attached value of -c.
func TestCodexForkWithOptionsAMQReadsGetsThePin(t *testing.T) {
	for name, options := range map[string]func(string) []string{
		"no options":                    func(string) []string { return nil },
		"--all, a flag, a value option": func(string) []string { return []string{"--all", "--yolo", "-m", "x"} },
		// Review finding on #3082: an attached value of -c is a config
		// override AMQ reads. It does not change where Codex opens.
		"an attached -c": func(string) []string { return []string{"-ccheck_for_update_on_startup=false"} },
	} {
		t.Run(name, func(t *testing.T) { checkForkLaunch(t, options, true) })
	}
}

// A fork with words that Codex only reads still gets the pin: -i with its
// files, or text after "--", which is the prompt.
func TestCodexForkWithFilesOrPromptGetsThePin(t *testing.T) {
	for name, options := range map[string]func(string) []string{
		"an attached -C after --": func(u string) []string { return []string{"--", "-C" + u} },
		// Review finding on #3082: -i only attaches files. It does not
		// change where Codex opens.
		"-i with a file": func(string) []string { return []string{"-i", "a.png"} },
	} {
		t.Run(name, func(t *testing.T) { checkForkLaunch(t, options, true) })
	}
}

// The seat's own app-server cannot be asked about a fork with an option
// AMQ cannot read.
func TestCodexForkWithOptionsAMQCannotReadHasNoProbe(t *testing.T) {
	_, config, launchDir, _ := newCodexProperModeHarness(t)
	bin := fakeForkCodexForTest(t, config, launchDir)
	args := []string{"fork", forkTestThread, "-C" + t.TempDir()}
	if plan, ok := planCodexStartupProbe(t.Context(), bin, args, launchDir, launchDir, false); ok {
		t.Fatalf("probe plan %+v; want none", plan)
	}
}
