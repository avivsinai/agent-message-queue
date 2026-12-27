package main

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/pi"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/zapgate"
)

// mkQueue makes root an AMQ queue and returns it.
func mkQueue(t *testing.T, root string) string {
	t.Helper()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	return root
}

// Bead agent-message-queue-2v97: a mistyped --root made a new empty queue
// there, and the endpoint ran on it and never got a message.
func TestARootWithoutAQueueIsRefusedAndStaysAsItIs(t *testing.T) {
	commands := map[string]func(root string) (int, string){
		"up": func(root string) (int, string) {
			sp := &fakeSpawner{procs: []fakeProc{{code: 0}}}
			code, err := up([]string{"--root", root}, io.Discard, io.Discard, func(string) spawner { return sp })
			if err == nil || sp.spawns != 0 {
				return code, "no refusal"
			}
			return code, err.Error()
		},
		"serve": func(root string) (int, string) {
			var stderr bytes.Buffer
			code := run([]string{"serve", "--root", root}, strings.NewReader(""), io.Discard, &stderr)
			return code, stderr.String()
		},
		"service install": func(root string) (int, string) {
			var stderr bytes.Buffer
			code := run([]string{"service", "install", "--root", root}, nil, io.Discard, &stderr)
			return code, stderr.String()
		},
		"link add": func(root string) (int, string) {
			var stderr bytes.Buffer
			code := run([]string{"link", "add", "example", "https://link.example.test", "--code", "K7Q4-M2XD", "--root", root}, strings.NewReader(""), io.Discard, &stderr)
			return code, stderr.String()
		},
		"attach": func(root string) (int, string) {
			code, err := attach([]string{"--self", "--native", "--root", root}, io.Discard, io.Discard)
			if err == nil {
				return code, "no refusal"
			}
			return code, err.Error()
		},
	}
	savedFind, savedCwd, savedHolder := findSelf, processCwd, processHolder
	t.Cleanup(func() { findSelf, processCwd, processHolder = savedFind, savedCwd, savedHolder })
	findSelf = func(string, string) (registry.Candidate, error) {
		return registry.Candidate{Kind: "pi", Target: "pi:s1", NativeSession: "pi:s1", PID: 7, Config: pi.Config("s1", "")}, nil
	}
	processCwd = func(int) (string, error) { return "/work/pi-proj", nil }
	processHolder = func(pid int) (launch.HolderIdentity, error) {
		return launch.HolderIdentity{PID: pid, ProcessStart: "1"}, nil
	}
	folders := []struct {
		name  string
		init  bool   // amq init can make a queue there
		holds string // the file in the folder
		want  string // the reason, when it is not the missing queue
	}{
		{name: "missing", init: true},
		{name: "empty", init: true},
		// Review of the refusal: amq init cannot work behind a broken link,
		// and must not run in a folder that amq-zap fills.
		{name: "behind a broken link"},
		{name: "waiting for a move"},
		// Review of the refusal: serve wrote a roster there, then failed.
		{name: "with a file named agents", holds: "agents"},
		// Bead agent-message-queue-ikhd: amq init made a queue inside the
		// folder that waits, up gave a raw file error for a file, and serve
		// told the owner of a copy to wait for a queue.
		{name: "session of a folder that waits", want: "the queue that amq-zap moves there has not arrived"},
		{name: "a file", want: "is not a folder"},
		{name: "copy of a folder that waits", holds: "meta/" + zapgate.MarkerName, want: "BINDING_COPIED: "},
		// Bead agent-message-queue-7qtp: only the folder directly above was
		// checked, and a binding that cannot be read counted as no binding.
		{name: "two levels below a folder that waits", want: "the queue that amq-zap moves there has not arrived"},
		{name: "below a queue in a folder that waits", init: true},
		{name: "two levels below an unreadable binding", want: filepath.Join("meta", zapgate.MarkerName) + ": "},
	}
	for name, command := range commands {
		for _, folder := range folders {
			t.Run(name+" "+folder.name, func(t *testing.T) {
				if name == "service install" && runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
					t.Skip("the login service is supported on macOS and Linux")
				}
				base := t.TempDir()
				home := filepath.Join(base, "home")
				t.Setenv("HOME", home)
				t.Setenv("USERPROFILE", home)
				t.Setenv("AM_ROOT", "")
				root := filepath.Join(base, "typo", "queue")
				made := filepath.Join(root, filepath.Dir(folder.holds))
				switch folder.name {
				case "missing", "session of a folder that waits", "a file":
					made = filepath.Dir(root)
				case "two levels below a folder that waits":
					made = base
				case "below a queue in a folder that waits":
					made = mkQueue(t, filepath.Dir(root))
					if err := os.WriteFile(filepath.Join(made, "meta", "config.json"), []byte("{}"), 0o600); err != nil {
						t.Fatal(err)
					}
				case "two levels below an unreadable binding":
					made = base
					// A link to itself: also the administrator cannot read it.
					if err := os.Symlink("meta", filepath.Join(base, "meta")); err != nil {
						t.Fatal(err)
					}
				case "behind a broken link":
					made = base
					if err := os.Symlink(filepath.Join(base, "disk"), filepath.Dir(root)); err != nil {
						t.Fatal(err)
					}
				}
				for _, dir := range []string{home, made} {
					if err := os.MkdirAll(dir, 0o700); err != nil {
						t.Fatal(err)
					}
				}
				holds := []byte("{}")
				waits := map[string]string{
					"waiting for a move":                   root,
					"session of a folder that waits":       filepath.Dir(root),
					"two levels below a folder that waits": base,
					"below a queue in a folder that waits": base,
					"copy of a folder that waits":          t.TempDir(),
				}[folder.name]
				if waits != "" {
					if err := zapgate.SlotAdd(waits, t.TempDir(), "e", "i"); err != nil {
						t.Fatal(err)
					}
					var err error
					if holds, err = os.ReadFile(zapgate.BindingPath(waits)); err != nil {
						t.Fatal(err)
					}
				}
				if folder.holds != "" || folder.name == "a file" {
					if err := os.WriteFile(filepath.Join(root, folder.holds), holds, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				want := folder.want
				if want == "" {
					want = "invalid: " + name + ": no AMQ queue at " + root
				}
				before := treeOf(t, base)
				code, text := command(root)
				if code != protocol.ExitActionRequired || !strings.Contains(text, want) ||
					strings.Contains(text, "amq init --root "+shQuote(root)+" --agents ") != folder.init {
					t.Errorf("exit %d, %q; want exit %d with %q, and amq init only where it works", code, text, protocol.ExitActionRequired, want)
				}
				if after := treeOf(t, base); !slices.Equal(after, before) {
					t.Errorf("the refusal changed the folders: %v, before %v", after, before)
				}
			})
		}
	}
}

// Review of agent-message-queue-ikhd: with a slash at the end of AM_ROOT, the
// refusal did not see the folder that waits and advised amq init below it.
func TestASlashAfterTheSessionPathDoesNotHideTheFolderThatWaits(t *testing.T) {
	home, waits := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := zapgate.SlotAdd(waits, t.TempDir(), "e", "i"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AM_ROOT", filepath.Join(waits, "s1")+string(filepath.Separator))
	var stderr bytes.Buffer
	code := run([]string{"serve"}, strings.NewReader(""), io.Discard, &stderr)
	if text := stderr.String(); code != protocol.ExitActionRequired ||
		!strings.Contains(text, "the queue that amq-zap moves there has not arrived") || strings.Contains(text, "amq init") {
		t.Errorf("exit %d, %q; want exit %d that says the queue has not arrived, without amq init", code, text, protocol.ExitActionRequired)
	}
}

// The first setup of a machine starts up on a machine root that holds only
// the state folder that service install or attach made. A queue that lost its
// agents folder is damaged, not missing, and up completes it.
func TestUpMakesTheMachineRootAQueueAndCompletesADamagedOne(t *testing.T) {
	for _, tc := range []struct{ name, holds string }{
		{"machine root", filepath.Join(stateDirName, "manifest.json")},
		{"damaged queue", filepath.Join("meta", "config.json")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			root := filepath.Join(home, "project-queue")
			if tc.name == "machine root" {
				var err error
				if root, err = binding.MachineRoot(); err != nil {
					t.Fatal(err)
				}
			}
			file := filepath.Join(root, tc.holds)
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			sp := &fakeSpawner{procs: []fakeProc{{code: 0}}}
			code, err := up([]string{"--root", root}, io.Discard, io.Discard, func(string) spawner { return sp })
			if code != 0 || err != nil || sp.spawns != 1 {
				t.Fatalf("up = %d, %v with %d spawns; want a supervised serve", code, err, sp.spawns)
			}
			if _, err := os.Stat(filepath.Join(root, "agents")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Bead agent-message-queue-2v97: on a new machine, service status prints "service install
// --root <machine root>", and that command refused the missing folder.
func TestServiceInstallMakesTheMachineRootThatStatusPrints(t *testing.T) {
	home := canonicalTempDir(t)
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	printed, err := serviceRoot("", false)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := serviceRoot(printed, true); err != nil || got != printed {
		t.Fatalf("service install --root %s = %q, %v", printed, got, err)
	}
}

// treeOf lists every path below dir.
func treeOf(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	if err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		paths = append(paths, path)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return paths
}
