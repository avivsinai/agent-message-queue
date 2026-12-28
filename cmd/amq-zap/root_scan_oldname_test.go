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
// clears it. The last row is from the review of agent-message-queue-d4ip: the
// steps of the refusal deleted the request that an answer from another session
// still needed.
func TestOldRemoteAnswerNameRefusalNamesTheStep(t *testing.T) {
	const id = "2026-12-24T07:49:18.535Z_reply_f41e12c4_f358000ffbdc"
	for _, tc := range []struct{ file, unsent, step string }{
		{"inbox/new/" + id + ".md", "", "amq read --me alice --id '" + id + "' --root 'BASE'"},
		{"inbox/cur/" + id + ".md", "", "deletes the read history of all mailboxes there: amq cleanup --root 'BASE' --history-older-than 1m --yes"},
		{"receipts/" + id + "__alice__read.json", "", "amq thread open --me alice --owed-to alice --max-age 0 --json --root 'BASE'; amq thread settle --me alice --older-than 0 --thread THREAD --root 'BASE'"},
		{"receipts/" + id + "__alice__drained.json", "s1/agents/remote/extensions/remote/replies/2026-12-24T07-49-18.535Z_pid1_00000001.json", "this answer was not delivered; run amq-remote up --root 'BASE/s1'"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			base, _ := slot(t, func(b string) {
				mustOK(t, fsq.EnsureAgentDirs(b, "alice"))
				put(t, b+"/agents/alice/"+tc.file, []byte("inert"))
				if tc.unsent != "" {
					mustOK(t, fsq.EnsureAgentDirs(b+"/s1", "remote"))
					put(t, b+"/"+tc.unsent, []byte(`{"to":"alice","sent":false}`))
				}
			})
			// The refusal prints the physical path; the temporary folder of
			// macOS is behind a symlink.
			base, err := filepath.EvalSymlinks(base)
			mustOK(t, err)
			_, err = offline("export", base, t.TempDir()+"/snapshot.tar", "")
			step := strings.ReplaceAll(tc.step, "BASE", base)
			if err == nil || !strings.Contains(err.Error(), step) {
				t.Fatalf("refusal %v, want the step %q", err, step)
			}
		})
	}
}
