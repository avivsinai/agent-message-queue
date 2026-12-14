//go:build unix

package zapprocess

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// Codex review of c18690a51 found that argv0 parsing lost an AMQ executable
// whose path contained a space. Keep kernel executable identity independent
// of argv, and preserve a typed refusal when its start cannot be parsed.
func TestCheckWritersSpacedExecutablePath(t *testing.T) {
	listing := []byte("42 Sun Dec 13 12:00:00 2026 amq /Applications/My Tools/amq wake check --root /private/path\n" +
		"43 Sun Nope 13 12:00:00 2026 amq /usr/local/bin/amq drain\n")
	processes, err := parseProcessList(listing)
	if err != nil {
		t.Fatal(err)
	}
	if len(processes) != 2 {
		t.Fatalf("len(processes) = %d, want 2", len(processes))
	}
	if got := strings.Join(processes[0].args, " "); got != "wake check --root /private/path" {
		t.Fatalf("args after spaced argv0 = %q", got)
	}
	err = checkWriters(processes[:1], time.Date(2026, 12, 13, 12, 0, 1, 0, time.Local), 0, remoteScan{})
	var refusal *WritersUnresolvedError
	if !errors.As(err, &refusal) {
		t.Fatalf("error = %v, want typed refusal", err)
	}
	if refusal.PID != 42 || refusal.Executable != "amq" || refusal.Subcommand != "wake" {
		t.Fatalf("refusal = %+v", refusal)
	}
	if strings.Contains(err.Error(), "private") || strings.Contains(err.Error(), "Tools") {
		t.Fatalf("refusal exposes argv: %v", err)
	}
	err = checkWriters(processes[1:], time.Date(2026, 12, 13, 12, 0, 1, 0, time.Local), 0, remoteScan{})
	if !errors.As(err, &refusal) || refusal.PID != 43 {
		t.Fatalf("unknown start error = %v, want pid 43 typed refusal", err)
	}
}

func TestCheckWritersNewerProcessDoesNotNeedArgv(t *testing.T) {
	// Another plan process can have a rewritten or unusual argv. A known
	// later start is sufficient to pass it without parsing that argv.
	err := checkWriters([]process{{pid: 44, executable: "amq-zap", started: time.Now(), startKnown: true}}, time.Now().Add(-time.Minute), 0, remoteScan{})
	if err != nil {
		t.Fatal(err)
	}
}
