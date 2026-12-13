package zapprocess

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCheckWriters(t *testing.T) {
	created := time.Date(2026, 12, 13, 12, 0, 0, 500000000, time.UTC)
	before := created.Add(-time.Second)
	sameSecond := created.Truncate(time.Second)
	after := created.Add(time.Second)
	tests := []struct {
		name    string
		process process
		want    string
		wantErr bool
	}{
		{name: "old one shot", process: process{pid: 42, executable: "/usr/local/bin/amq", args: []string{"send", "--to", "private-name"}, started: before, startKnown: true}, want: "WRITERS_UNRESOLVED: pid 42 (amq send) started before slot registration; let it finish or stop it, then rerun plan", wantErr: true},
		{name: "unknown start fails closed", process: process{pid: 43, executable: "amq", args: []string{"drain"}}, wantErr: true},
		{name: "registration second fails closed", process: process{pid: 44, executable: "amq", args: []string{"drain"}, started: sameSecond, startKnown: true}, wantErr: true},
		{name: "later instant in registration second fails closed", process: process{pid: 44, executable: "amq", args: []string{"drain"}, started: sameSecond.Add(900000000), startKnown: true}, wantErr: true},
		{name: "later second passes", process: process{pid: 45, executable: "amq", args: []string{"drain"}, started: after, startKnown: true}},
		{name: "bare wake excluded", process: process{pid: 46, executable: "amq", args: []string{"wake", "--me", "private-name"}, started: before, startKnown: true}},
		{name: "wake after global flag excluded", process: process{pid: 46, executable: "amq", args: []string{"--no-update-check", "wake", "--me", "private-name"}, started: before, startKnown: true}},
		{name: "wake check refused", process: process{pid: 46, executable: "amq", args: []string{"wake", "check", "--me", "private-name"}, started: before, startKnown: true}, want: "WRITERS_UNRESOLVED: pid 46 (amq wake) started before slot registration; let it finish or stop it, then rerun plan", wantErr: true},
		{name: "monitor excluded", process: process{pid: 47, executable: "amq", args: []string{"monitor"}, started: before, startKnown: true}},
		{name: "keepalive excluded", process: process{pid: 48, executable: "/opt/amq-keepalive", started: before, startKnown: true}},
		{name: "board watcher excluded", process: process{pid: 49, executable: "amq-board", args: []string{"sync", "--watch"}, started: before, startKnown: true}},
		{name: "board server excluded", process: process{pid: 50, executable: "amq-board", args: []string{"serve"}, started: before, startKnown: true}},
		{name: "board one shot refused", process: process{pid: 51, executable: "amq-board", args: []string{"sync"}, started: before, startKnown: true}, wantErr: true},
		{name: "pre-lease remote refused", process: process{pid: 52, executable: "amq-remote", args: []string{"serve"}, started: before, startKnown: true}, wantErr: true},
		{name: "pre-lease bridge refused", process: process{pid: 53, executable: "amq-bridge", args: []string{"up"}, started: before, startKnown: true}, wantErr: true},
		{name: "companion refused", process: process{pid: 54, executable: "amq-acp", args: []string{"serve"}, started: before, startKnown: true}, wantErr: true},
		{name: "non AMQ ignored", process: process{pid: 55, executable: "not-amq", args: []string{"send"}, started: before, startKnown: true}},
		{name: "option value is not subcommand", process: process{pid: 56, executable: "amq", args: []string{"--root", "private-path", "drain"}, started: before, startKnown: true}, want: "WRITERS_UNRESOLVED: pid 56 (amq drain) started before slot registration; let it finish or stop it, then rerun plan", wantErr: true},
		{name: "unknown option is unresolved", process: process{pid: 57, executable: "amq", args: []string{"--private-value", "drain"}, started: before, startKnown: true}, want: "WRITERS_UNRESOLVED: pid 57 (amq unknown) started before slot registration; let it finish or stop it, then rerun plan", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkWriters([]process{tt.process}, created)
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.want != "" && err.Error() != tt.want {
				t.Fatalf("error = %q, want %q", err, tt.want)
			}
			if tt.wantErr {
				var refusal *WritersUnresolvedError
				if !errors.As(err, &refusal) {
					t.Fatalf("error is not a typed refusal: %T", err)
				}
			}
		})
	}
}

// Codex review of c18690a51 found that argv0 parsing lost an AMQ executable
// whose path contained a space. Keep kernel executable identity independent
// of argv, and preserve a typed refusal when its start cannot be parsed.
func TestCheckWritersSpacedExecutablePath(t *testing.T) {
	listing := []byte("42 Sun Dec 13 12:00:00 2026 amq /Applications/My Tools/amq wake check --root /private/path\n" +
		"43 not-a-date here either amq amq drain\n")
	processes, err := parseProcessList(listing)
	if err != nil {
		t.Fatal(err)
	}
	err = checkWriters(processes, time.Date(2026, 12, 13, 12, 0, 1, 0, time.UTC))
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
	err = checkWriters(processes[1:], time.Date(2026, 12, 13, 12, 0, 1, 0, time.UTC))
	if !errors.As(err, &refusal) || refusal.PID != 43 {
		t.Fatalf("unknown start error = %v, want pid 43 typed refusal", err)
	}
}
