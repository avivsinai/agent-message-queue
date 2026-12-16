//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestOwnerLaunchPreviewReadsStructuredNonzeroExit(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "amq")
	const script = `#!/bin/sh
printf '%s\n' '{"schema":"amq/launch-close/v1","session":"source","generation":"g","dry_run":true,"outcome":"action_required","exit_code":6,"reason":"seat_live_or_unverified"}'
printf '%s\n' 'amq: seat_live_or_unverified' >&2
exit 6
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := execRunner{amqExe: exe}
	raw, err := runner.Run(t.Context(), dir, []string{"amq", "launch", "close", "--session", "source", "--dry-run", "--json"})
	if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || len(raw) == 0 {
		t.Fatalf("run = %d bytes, %v", len(raw), err)
	}
	var logs bytes.Buffer
	previous, flags := log.Writer(), log.Flags()
	log.SetOutput(&logs)
	log.SetFlags(0)
	t.Cleanup(func() { log.SetOutput(previous); log.SetFlags(flags) })
	report, err := ownerLaunchClosePreview(t.Context(), runner, dir, "source")
	if err != nil || report.Outcome != "action_required" || report.Reason != "seat_live_or_unverified" {
		t.Fatalf("preview = %+v, %v", report, err)
	}
	if strings.Contains(logs.String(), "amq failed:") {
		t.Fatalf("action-required launch state logged as acquisition failure: %s", logs.String())
	}
}

func TestOwnerSendRefusesReceiptFromNonzeroCommand(t *testing.T) {
	f := newAnswerFixture(t, buildAnswerCLI(t), "")
	runner := f.env.Run.(execRunner)
	exe := filepath.Join(t.TempDir(), "amq")
	script := `#!/bin/sh
if [ "$1" != "send" ]; then exec ` + strconv.Quote(runner.amqExe) + ` "$@"; fi
printf '%s\n' '{"id":"fake-message","thread":"p2p/user__worker","to":["worker"],"outbox":{"written":true}}'
printf '%s\n' 'amq: command result is uncertain' >&2
exit 1
`
	if err := os.WriteFile(exe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runner.amqExe = exe
	f.env.Run = runner
	state, err := f.store.ReadContext(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	q := board.AnswerRequest{Action: board.ActionSendHandle, ActionID: ownerSendTestID("A-000000000041"), Handle: "worker", Kind: "todo", Text: "Nonzero result"}
	result := submitOwnerSend(t.Context(), f.store, f.env, state, q, func(context.Context) bool { return true })
	if !result.Indeterminate || result.ID != "" {
		t.Fatalf("nonzero send receipt = %+v", result)
	}
	raw, err := os.ReadFile(filepath.Join(f.store.Dir, "owner-actions", q.ActionID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var record board.OwnerActionRecord
	if err := json.Unmarshal(raw, &record); err != nil || record.State != board.OwnerActionPending {
		t.Fatalf("saved nonzero send = %+v, %v", record, err)
	}
}
