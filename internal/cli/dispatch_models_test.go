package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/dispatch"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

func TestDispatchLandRefusesRemovedReviewModelOption(t *testing.T) {
	for _, tc := range []struct {
		name       string
		config     string
		wantRefuse bool
	}{
		{
			name:       "true_refuses",
			config:     `{"agents":["alpha-1","alpha-lead"],"version":1,"dispatch":{"require_different_review_model":true}}`,
			wantRefuse: true,
		},
		{
			name:       "non_bool_refuses",
			config:     `{"agents":["alpha-1","alpha-lead"],"version":1,"dispatch":{"require_different_review_model":"true"}}`,
			wantRefuse: true,
		},
		{
			name:   "false_lands",
			config: `{"agents":["alpha-1","alpha-lead"],"version":1,"dispatch":{"require_different_review_model":false}}`,
		},
		{
			name:   "absent_lands",
			config: `{"agents":["alpha-1","alpha-lead"],"version":1}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSendMailboxTestEnv(t)
			t.Setenv("HOME", t.TempDir())
			dir := t.TempDir()
			const builder, reviewer = "alpha-1", "alpha-lead"
			root := sessionRoot(t, dir, "alpha", builder, reviewer)
			base := filepath.Dir(root)
			configureSendTestRoot(t, base, builder, reviewer)
			pinSendSessionForTest(t, base, root, "alpha")
			configPath := filepath.Join(base, "meta", "config.json")
			if err := os.WriteFile(configPath, []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			assign := dispatchResult(t, root, dispatchTool, "assign", "item", "--me", reviewer, "--to", builder, "--body", "Build", "--tracker", "none")
			handoff := runSendJSONForTest(t, "--root", root, "--me", builder, "--to", reviewer, "--thread", assign.Thread,
				"--kind", "review_request", "--context", `{"handoff":{"commit":"`+landingTestHead+`"},"task_ref":"item"}`, "--body", "Review", "--json")
			goReview := runSendJSONForTest(t, "--root", root, "--me", reviewer, "--to", builder, "--thread", assign.Thread,
				"--refs", handoff["id"].(string), "--kind", "review_response", "--body", "GO "+landingTestHead, "--json")

			forge := landingTestForge{state: "OPEN"}
			out, _, err := captureEnvOutput(t, func() error {
				args := []string{"land", "item", "--me", reviewer, "--root", root, "--pr", "7", "--head", landingTestHead, "--tracker", "none", "--json"}
				return dispatchWithTools(args, forge.run, func(dispatch.DispatchPR) error { return nil })
			})
			if tc.wantRefuse {
				if exitcode.GetExitCode(err) != exitcode.ExitActionRequired || forge.state != "OPEN" {
					t.Fatalf("refusal: err=%v (exit %d), forge=%q, out=%s", err, exitcode.GetExitCode(err), forge.state, out)
				}
				if !strings.Contains(err.Error(), "dispatch.require_different_review_model") || !strings.Contains(err.Error(), "delete") {
					t.Fatalf("refusal text = %q, want removed option and delete guidance", err.Error())
				}
				return
			}
			if err != nil {
				t.Fatalf("land error: %v (out=%s)", err, out)
			}
			var landed dispatch.Result
			if e := json.Unmarshal([]byte(out), &landed); e != nil || landed.Landing == nil {
				t.Fatalf("land: %s, %v", out, e)
			}
			if landed.Landing.Review != goReview["id"] || !landed.Landing.Finished || forge.state != "MERGED" {
				t.Fatalf("land: %s", out)
			}
		})
	}
}
