package loginservice

import (
	"io"
	"os"
	"strings"
	"testing"
)

// Bead agent-message-queue-bp1h: fixed service prefixes lost tools installed
// in valid user directories. The installer environment is the public contract
// for both renderers; it needs no service manager or child process.
func TestRenderPreservesInstallerPath(t *testing.T) {
	for _, tc := range []struct {
		name string
		path []string
		want []string
	}{
		{
			name: "preserve and deduplicate",
			path: []string{"/site/tools", "/opt/homebrew/bin", "/site/tools", "/usr/bin", "/bin", "/usr/sbin", "/sbin"},
			want: []string{"/opt/homebrew/bin", "/site/tools", "/usr/bin", "/bin", "/usr/sbin", "/sbin"},
		},
		{
			name: "preserve systemd specifier escaping",
			path: []string{"/site/100%tools", "/usr/bin"},
			want: []string{"/opt/homebrew/bin", "/site/100%tools", "/usr/bin"},
		},
		{
			name: "drop control character entry",
			path: []string{"/site/tools", "/unsafe\npath", "/usr/bin"},
			want: []string{"/opt/homebrew/bin", "/site/tools", "/usr/bin"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", strings.Join(tc.path, string(os.PathListSeparator)))
			unit := Unit{
				Program: "amq-board",
				Label:   "io.github.avivsinai.amq-board.test",
				Name:    "amq-board-test.service",
				Marker:  "written by amq-board service install",
				Exe:     "/opt/homebrew/bin/amq-board",
			}
			for _, platform := range []string{"darwin", "linux"} {
				stderr := capturePathWarning(t, func() {
					want := strings.Join(tc.want, string(os.PathListSeparator))
					got, err := Render(platform, unit)
					if err != nil {
						t.Fatal(err)
					}
					var path string
					if platform == "darwin" {
						var present bool
						_, _, _ = plistSettings(got, &path, &present)
						if !present {
							t.Fatal("rendered plist has no PATH")
						}
					} else {
						for line := range strings.SplitSeq(string(got), "\n") {
							if value, ok := systemdPATH(line); ok {
								path = value
							}
						}
					}
					if path != want {
						t.Fatalf("%s PATH = %q, want %q:\n%s", platform, path, want, got)
					}
				})
				if tc.name == "drop control character entry" {
					want := "amq-board: dropping PATH entry 2: contains a control character\n"
					if stderr != want {
						t.Errorf("warning = %q, want %q", stderr, want)
					}
				}
			}
		})
	}
}

// bp1h: an empty stored PATH differs from a unit without a PATH setting.
func TestInstalledPathPreservesEmptyVersusAbsent(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		present         bool
	}{
		{name: "absent", raw: "<plist><dict></dict></plist>"},
		{name: "empty", raw: "<plist><dict><key>EnvironmentVariables</key><dict><key>PATH</key><string></string></dict></dict></plist>", present: true},
		{name: "set", raw: "<plist><dict><key>EnvironmentVariables</key><dict><key>PATH</key><string>/one:/two</string></dict></dict></plist>", want: "/one:/two", present: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			var present bool
			_, _, _ = plistSettings([]byte(tc.raw), &got, &present)
			if got != tc.want || present != tc.present {
				t.Fatalf("PATH = %q, present %v; want %q, %v", got, present, tc.want, tc.present)
			}
		})
	}
	if got, present := systemdPATH(`Environment="PATH="`); got != "" || !present {
		t.Fatalf("empty systemd PATH = %q, %v", got, present)
	}
	if _, present := systemdPATH("ExecStart=amq"); present {
		t.Fatal("unit without PATH reported one")
	}
}

func TestRenderLoginItemAssociationOnlyOnDarwin(t *testing.T) {
	unit := Unit{Program: "amq-remote", Label: "test", Name: "test.service", Marker: "written by amq-remote", Exe: "/opt/homebrew/bin/amq-remote"}
	for _, platform := range []string{"darwin", "linux"} {
		raw, err := Render(platform, unit)
		if err != nil {
			t.Fatal(err)
		}
		associated := strings.Contains(string(raw), "<key>AssociatedBundleIdentifiers</key>\n\t<string>"+AssociatedBundleIdentifier+"</string>")
		if associated != (platform == "darwin") {
			t.Fatalf("%s association = %v:\n%s", platform, associated, raw)
		}
		if platform == "darwin" && strings.Index(string(raw), "AssociatedBundleIdentifiers") > strings.Index(string(raw), "ProgramArguments") {
			t.Fatalf("association follows ProgramArguments:\n%s", raw)
		}
	}
}

func TestSameDefinition(t *testing.T) {
	unit := Unit{Program: "amq-remote", Label: "test", Name: "test.service", Marker: "written by amq-remote", Exe: "/opt/homebrew/bin/amq-remote"}
	rendered, err := Render("darwin", unit)
	if err != nil {
		t.Fatal(err)
	}
	association := "\t<key>AssociatedBundleIdentifiers</key>\n\t<string>" + AssociatedBundleIdentifier + "</string>\n"
	legacy := strings.Replace(string(rendered), association, "", 1)
	changed := strings.Replace(legacy, unit.Exe, "/tmp/amq-remote", 1)
	for _, tc := range []struct {
		name      string
		installed []byte
		want      bool
	}{
		{name: "identical", installed: rendered, want: true},
		{name: "only bundle association missing", installed: []byte(legacy), want: true},
		{name: "another definition difference", installed: []byte(changed), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SameDefinition(tc.installed, rendered); got != tc.want {
				t.Fatalf("SameDefinition = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRenderRejectsStoredControlCharacter(t *testing.T) {
	_, err := Render("linux", Unit{
		Program: "amq-board", Label: "test", Name: "test.service", Marker: "written by amq-board",
		Exe: "/usr/bin/amq-board", PathEnv: "/safe/\npath", HasPathEnv: true,
	})
	if err == nil || !strings.Contains(err.Error(), "service PATH contains a control character") {
		t.Fatalf("Render error = %v", err)
	}
}

func capturePathWarning(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = write
	done := make(chan string, 1)
	go func() {
		data, _ := io.ReadAll(read)
		done <- string(data)
	}()
	defer func() {
		os.Stderr = old
		_ = read.Close()
		_ = write.Close()
	}()
	fn()
	os.Stderr = old
	if err := write.Close(); err != nil {
		t.Fatal(err)
	}
	return <-done
}
