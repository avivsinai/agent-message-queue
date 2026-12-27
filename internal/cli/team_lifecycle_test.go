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
		root, declared := teamCLIFixture(t, "alpha", team.OriginDeclared)
		launched := declared
		launched.Name, launched.Session = "beta", "beta"
		launched.Origin, launched.DeclarationFact = team.OriginLaunched, ""
		launched.SubjectDigest = "sha256:" + strings.Repeat("c", 64)
		launched.Lead.Handle = "beta-lead"
		launched.Coders = nil
		if err := team.EnsureRecord(root, launched); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "extensions", "amq-team", "teams", "broken.json")
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
		stdout, _, err := captureEnvOutput(t, func() error { return runTeamList([]string{"--root", root, "--json"}) })
		var listing team.ListResult
		if err != nil || json.Unmarshal([]byte(stdout), &listing) != nil || len(listing.Teams) != 2 || len(listing.Skipped) != 1 || listing.Teams[0].Name != "alpha" || listing.Teams[1].Name != "beta" {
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
		setup   func(t *testing.T, root string)
		exit    int
		reason  string
	}{
		{name: "launched close", want: "close", origin: team.OriginLaunched, session: "alpha", exit: ExitError, reason: "this team was launched; to end it, run amq launch close --session alpha --stop, then amq session remove alpha"},
		{name: "launched open", want: "open", origin: team.OriginLaunched, session: "alpha", exit: ExitError, reason: "this team was launched; use amq launch --session alpha --resume-only"},
		{name: "missing record", want: "close", origin: team.OriginDeclared, session: "missing", exit: ExitNotFound},
		{name: "corrupt record", want: "open", origin: team.OriginDeclared, session: "alpha", corrupt: true, exit: ExitActionRequired},
		{name: "reopen without child", want: "open", origin: team.OriginDeclared, session: "alpha", exit: ExitNotFound, reason: `session "alpha" not found at `, setup: func(t *testing.T, root string) {
			if err := runTeamClose([]string{"alpha"}); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(filepath.Join(root, "alpha")); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "reopen with launch binding", want: "open", origin: team.OriginDeclared, session: "alpha", exit: ExitActionRequired, setup: func(t *testing.T, root string) {
			if err := runTeamClose([]string{"alpha"}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "alpha", "meta", "launch", "binding.json")
			if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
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
			if test.setup != nil {
				test.setup(t, root)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stdout, _, err := captureEnvOutput(t, func() error { return runTeam([]string{test.want, "--json", test.session}) })
			if GetExitCode(err) != test.exit || stdout != "" {
				t.Fatalf("error = %v, exit %d, stdout %q; want exit %d and no stdout", err, GetExitCode(err), stdout, test.exit)
			}
			if !strings.HasPrefix(err.Error(), test.reason) {
				t.Fatalf("reason = %q, want %q", err.Error(), test.reason)
			}
			after, readErr := os.ReadFile(path)
			if readErr != nil || !bytes.Equal(before, after) {
				t.Fatalf("refusal changed record bytes: %v", readErr)
			}
			if test.origin == team.OriginLaunched {
				locks, globErr := filepath.Glob(filepath.Join(root, "meta", "launch", "create-*.lock"))
				if globErr != nil || len(locks) != 0 {
					t.Fatalf("launched refusal created locks %v: %v", locks, globErr)
				}
			}
		})
	}
}
