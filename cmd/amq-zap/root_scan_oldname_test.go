//go:build darwin || linux

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Regression for bead agent-message-queue-6rc2: AMQ Remote 0.296.0 put a ':' in
// the names of its answers, and the refusal of such a name gave no step that
// clears it.
func TestOldRemoteAnswerNameRefusalNamesTheStep(t *testing.T) {
	const id = "2026-12-24T07:49:18.535Z_reply_f41e12c4_f358000ffbdc"
	for file, step := range map[string]string{
		"inbox/new/" + id + ".md":               "amq read --me alice --id '" + id + "' --root '",
		"inbox/cur/" + id + ".md":               "deletes the read history of all mailboxes there: amq cleanup --history-older-than 1m",
		"receipts/" + id + "__alice__read.json": "amq thread settle --me alice",
	} {
		t.Run(file, func(t *testing.T) {
			base, _ := slot(t, func(b string) {
				mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
				put(t, b+"/agents/alice/"+file, []byte("inert"))
			})
			// The refusal prints the physical path; the temporary folder of
			// macOS is behind a symlink.
			base, err := filepath.EvalSymlinks(base)
			mustOK(t, err)
			_, err = offline("export", base, t.TempDir()+"/snapshot.tar", "")
			if err == nil || !strings.Contains(err.Error(), step) || !strings.Contains(err.Error(), "--root '"+base+"'") {
				t.Fatalf("refusal %v, want the step %q for the queue %s", err, step, base)
			}
		})
	}
}
