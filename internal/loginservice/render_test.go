package loginservice

import (
	"os"
	"strings"
	"testing"
)

// Bead agent-message-queue-bp1h: fixed service prefixes lost tools installed
// in valid user directories. The installer environment is the public contract
// for both renderers; it needs no service manager or child process.
func TestRenderPreservesInstallerPath(t *testing.T) {
	t.Setenv("PATH", strings.Join([]string{"/site/tools", "/opt/homebrew/bin", "/site/tools", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, string(os.PathListSeparator)))
	unit := Unit{
		Program: "amq-board",
		Label:   "io.github.avivsinai.amq-board.test",
		Name:    "amq-board-test.service",
		Marker:  "written by amq-board service install",
		Exe:     "/opt/homebrew/bin/amq-board",
	}
	want := strings.Join([]string{"/opt/homebrew/bin", "/site/tools", "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, string(os.PathListSeparator))
	for _, tc := range []struct {
		platform string
		marker   string
	}{
		{platform: "darwin", marker: "<key>PATH</key>"},
		{platform: "linux", marker: `Environment="PATH=`},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			got, err := Render(tc.platform, unit)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(got), "\n")
			for i, line := range lines {
				if !strings.Contains(line, tc.marker) {
					continue
				}
				if tc.platform == "darwin" && i+1 < len(lines) {
					line = lines[i+1]
				}
				if strings.Contains(line, want) {
					return
				}
			}
			t.Fatalf("unit does not preserve installer PATH %q:\n%s", want, got)
		})
	}
}
