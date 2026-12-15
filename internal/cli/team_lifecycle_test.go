package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/team"
)

func TestTeamListOfflineShowsSkippedAndCreatesNothing(t *testing.T) {
	t.Run("missing layer", func(t *testing.T) {
		root, _ := teamCLIFixture(t, "alpha", team.OriginDeclared)
		layer := filepath.Join(root, "extensions", "amq-team")
		if err := os.RemoveAll(layer); err != nil {
			t.Fatal(err)
		}
		stdout, _, err := captureEnvOutput(t, func() error { return runTeamList([]string{"--root", root, "--json"}) })
		if err != nil || !strings.Contains(stdout, `"teams": []`) || !strings.Contains(stdout, `"skipped": []`) {
			t.Fatalf("empty list = %q, %v", stdout, err)
		}
		if _, err := os.Lstat(layer); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("list recreated layer: %v", err)
		}
	})
	t.Run("valid and skipped", func(t *testing.T) {
		root, _ := teamCLIFixture(t, "alpha", team.OriginDeclared)
		path := filepath.Join(root, "extensions", "amq-team", "teams", "broken.json")
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, _, err := captureEnvOutput(t, func() error { return runTeamList([]string{"--root", root, "--json"}) })
		var listing team.ListResult
		if err != nil || json.Unmarshal([]byte(stdout), &listing) != nil || len(listing.Teams) != 1 || len(listing.Skipped) != 1 {
			t.Fatalf("list = %q, %+v, %v", stdout, listing, err)
		}
	})
}

func TestTeamLifecycleRefusals(t *testing.T) {
	for _, test := range []struct {
		name    string
		want    string
		origin  string
		session string
		corrupt bool
		exit    int
		reason  string
	}{
		{name: "launched close", want: "closed", origin: team.OriginLaunched, session: "alpha", exit: ExitError, reason: "this team was launched; use amq launch close --session alpha"},
		{name: "launched open", want: "open", origin: team.OriginLaunched, session: "alpha", exit: ExitError, reason: "this team was launched; use amq launch close --session alpha"},
		{name: "missing record", want: "closed", origin: team.OriginDeclared, session: "missing", exit: ExitNotFound},
		{name: "corrupt record", want: "open", origin: team.OriginDeclared, session: "alpha", corrupt: true, exit: ExitActionRequired},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, _ := teamCLIFixture(t, "alpha", test.origin)
			t.Setenv(envRoot, root)
			path := filepath.Join(root, "extensions", "amq-team", "teams", "alpha.json")
			if test.corrupt {
				if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stdout, _, err := captureEnvOutput(t, func() error { return runTeamLifecycle(test.want, []string{"--json", test.session}) })
			if GetExitCode(err) != test.exit {
				t.Fatalf("error = %v, exit %d; want %d", err, GetExitCode(err), test.exit)
			}
			var result teamLifecycleResult
			if err := json.Unmarshal([]byte(stdout), &result); err != nil {
				t.Fatal(err)
			}
			if result.Schema != "amq/team-lifecycle/v1" || result.Name != test.session || result.Wanted != test.want || result.Outcome != "action_required" {
				t.Fatalf("refusal = %+v", result)
			}
			if test.reason != "" && result.Reason != test.reason {
				t.Fatalf("reason = %q, want %q", result.Reason, test.reason)
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("refusal changed record bytes: %v", readErr)
			}
		})
	}
}
