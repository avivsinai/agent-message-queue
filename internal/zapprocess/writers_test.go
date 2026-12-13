package zapprocess

import (
	"errors"
	"testing"
	"time"
)

func TestCheckWriters(t *testing.T) {
	created := time.Date(2026, 12, 13, 12, 0, 0, 500000000, time.UTC)
	before := created.Add(-time.Second)
	sameSecond := created.Truncate(time.Second)
	after := created.Add(time.Second)
	tests := []struct {
		name       string
		process    process
		want       string
		wantErr    bool
	}{
		{name: "old one shot", process: process{pid: 42, executable: "/usr/local/bin/amq", args: []string{"amq", "send", "--to", "private-name"}, started: before, startKnown: true}, want: "WRITERS_UNRESOLVED: pid 42 (amq send) started before slot registration; let it finish or stop it, then rerun plan", wantErr: true},
		{name: "unknown start fails closed", process: process{pid: 43, executable: "amq", args: []string{"amq", "drain"}}, wantErr: true},
		{name: "registration second fails closed", process: process{pid: 44, executable: "amq", args: []string{"amq", "drain"}, started: sameSecond, startKnown: true}, wantErr: true},
		{name: "later instant in registration second fails closed", process: process{pid: 44, executable: "amq", args: []string{"amq", "drain"}, started: sameSecond.Add(900000000), startKnown: true}, wantErr: true},
		{name: "later second passes", process: process{pid: 45, executable: "amq", args: []string{"amq", "drain"}, started: after, startKnown: true}},
		{name: "wake excluded", process: process{pid: 46, executable: "amq", args: []string{"amq", "--no-update-check", "wake", "--me", "private-name"}, started: before, startKnown: true}},
		{name: "monitor excluded", process: process{pid: 47, executable: "amq", args: []string{"amq", "monitor"}, started: before, startKnown: true}},
		{name: "keepalive excluded", process: process{pid: 48, executable: "/opt/amq-keepalive", args: []string{"amq-keepalive"}, started: before, startKnown: true}},
		{name: "board watcher excluded", process: process{pid: 49, executable: "amq-board", args: []string{"amq-board", "sync", "--watch"}, started: before, startKnown: true}},
		{name: "board server excluded", process: process{pid: 50, executable: "amq-board", args: []string{"amq-board", "serve"}, started: before, startKnown: true}},
		{name: "board one shot refused", process: process{pid: 51, executable: "amq-board", args: []string{"amq-board", "sync"}, started: before, startKnown: true}, wantErr: true},
		{name: "pre-lease remote refused", process: process{pid: 52, executable: "amq-remote", args: []string{"amq-remote", "serve"}, started: before, startKnown: true}, wantErr: true},
		{name: "pre-lease bridge refused", process: process{pid: 53, executable: "amq-bridge", args: []string{"amq-bridge", "up"}, started: before, startKnown: true}, wantErr: true},
		{name: "companion refused", process: process{pid: 54, executable: "amq-acp", args: []string{"amq-acp", "serve"}, started: before, startKnown: true}, wantErr: true},
		{name: "non AMQ ignored", process: process{pid: 55, executable: "not-amq", args: []string{"not-amq", "send"}, started: before, startKnown: true}},
		{name: "option value is not subcommand", process: process{pid: 56, executable: "amq", args: []string{"amq", "--root", "wake", "drain"}, started: before, startKnown: true}, want: "WRITERS_UNRESOLVED: pid 56 (amq drain) started before slot registration; let it finish or stop it, then rerun plan", wantErr: true},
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
