//go:build darwin || linux

package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

func callSessionRestore(t *testing.T, args ...string) (sessionRestoreResult, error) {
	t.Helper()
	out, runErr := captureEnvStdout(t, func() error {
		return runSession(append([]string{"restore", "--json"}, args...))
	})
	var result sessionRestoreResult
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		t.Fatalf("decode session restore output: %v (%s)", err, out)
	}
	return result, runErr
}

// sessionFilesForTest maps each path below root to its content.
func sessionFilesForTest(t *testing.T, root string) map[string]string {
	t.Helper()
	files := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			files[rel] = "folder"
			return nil
		}
		data, err := os.ReadFile(path)
		files[rel] = string(data)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return files
}

func writeLaunchDeclarationForTest(t *testing.T, project, session string) {
	t.Helper()
	path := filepath.Join(project, setupConfigPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := `{"schema":1,"default_session":"` + session + `","layout":{"type":"main"},"agents":[{"handle":"` + session + `-lead","command":["claude"]}]}`
	if _, err := launch.ParseProjectConfig(path, []byte(data)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestSessionRestoreBringsARemovedSessionBack(t *testing.T) {
	for _, origin := range []string{team.OriginDeclared, team.OriginLaunched} {
		t.Run(origin, func(t *testing.T) {
			fixture := newSessionRemoveTestFixture(t, "demo", "alpha", "beta")
			fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
			fixture.publishExitedSeat(t, "beta", launch.CodexProvider)
			fixture.recordTeam(t, origin)
			writeLaunchDeclarationForTest(t, fixture.project, "demo")
			runSendJSONForTest(t, "--root", fixture.root, "--me", "alpha", "--to", "user",
				"--kind", "question", "--thread", "p2p/alpha__user", "--subject", "Owner decision", "--body", "Choose", "--json")
			identity, err := resolveTreeIdentityToken(fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
			if err != nil {
				t.Fatalf("session remove: %v (%s)", err, out)
			}
			archive := decodeSessionRemoveResult(t, out).ArchivePath
			before := sessionFilesForTest(t, archive)
			if err := os.WriteFile(filepath.Join(filepath.Dir(archive), ".DS_Store"), nil, 0o600); err != nil {
				t.Fatal(err)
			}

			planned, err := callSessionRestore(t, "--root", fixture.base, "--dry-run", "demo")
			if err != nil || planned.Outcome != "would_restore" || planned.TeamRecord != "would_open" || dirExists(fixture.root) {
				t.Fatalf("dry run = %+v, %v", planned, err)
			}
			if origin == team.OriginLaunched {
				// A newer team replaced the launch declaration of the project.
				writeLaunchDeclarationForTest(t, fixture.project, "newer")
				refused, err := callSessionRestore(t, "--root", fixture.base, "demo")
				record, recordErr := team.ReadRecord(fixture.base, "demo")
				if GetExitCode(err) != ExitActionRequired || refused.Reason != "project_declaration_replaced" || !dirExists(archive) || dirExists(fixture.root) || recordErr != nil || record.State != "closed" {
					t.Fatalf("replaced declaration = %+v, %v; record %+v, %v", refused, err, record, recordErr)
				}
				writeLaunchDeclarationForTest(t, fixture.project, "demo")
			}

			restored, err := callSessionRestore(t, "--root", fixture.base, "demo")
			if err != nil || restored.Outcome != "restored" || restored.TeamRecord != "open" || restored.ArchivePath != archive || restored.WithdrawnRequests != 1 || restored.UserUnread != 1 {
				t.Fatalf("restore = %+v, %v", restored, err)
			}
			if wantLaunch := origin == team.OriginLaunched; wantLaunch != (restored.Next == "amq launch --session demo --resume-only") {
				t.Fatalf("next command = %q", restored.Next)
			}
			after := sessionFilesForTest(t, fixture.root)
			if len(after) != len(before) {
				t.Fatalf("restored %d paths, archived %d", len(after), len(before))
			}
			for path, content := range before {
				if after[path] != content {
					t.Fatalf("%s changed in the restore", path)
				}
			}
			// The saved conversations are bound to this identity.
			if same, err := resolveTreeIdentityToken(fixture.root); err != nil || same != identity {
				t.Fatalf("tree identity = %s, %v; want %s", same, err, identity)
			}
			if record, err := team.ReadRecord(fixture.base, "demo"); err != nil || record.State != "open" || record.ClosedUTC != "" {
				t.Fatalf("team record = %+v, %v", record, err)
			}
			who, err := captureEnvStdout(t, func() error { return runWho([]string{"--root", fixture.base, "--json"}) })
			if err != nil || !strings.Contains(who, `"demo"`) {
				t.Fatalf("who = %v (%s)", err, who)
			}
		})
	}
}

func TestSessionRestoreStoppedBeforeTheMoveIsFinishedByEitherCommand(t *testing.T) {
	for _, origin := range []string{team.OriginDeclared, team.OriginLaunched} {
		for _, finish := range []string{"restore", "remove"} {
			t.Run(origin+"/"+finish, func(t *testing.T) {
				fixture := newSessionRemoveTestFixture(t, "demo", "alpha")
				fixture.publishExitedSeat(t, "alpha", launch.ClaudeProvider)
				fixture.recordTeam(t, origin)
				out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
				if err != nil {
					t.Fatalf("session remove: %v (%s)", err, out)
				}
				archive := decodeSessionRemoveResult(t, out).ArchivePath
				afterSessionRestoreRecordOpen = func() { panic("stop before the move") }
				func() {
					defer func() {
						_ = recover()
						afterSessionRestoreRecordOpen = func() {}
					}()
					_ = withSessionArchiveBase("restore", &commonFlags{Root: fixture.base}, "demo", false, func(root *fsq.DeliveryRoot, base string) error {
						return runSessionRestoreAtBase(&sessionRestoreResult{}, root, base, "demo", "")
					})
				}()
				if record, err := team.ReadRecord(fixture.base, "demo"); err != nil || record.State != "open" || !dirExists(archive) || dirExists(fixture.root) {
					t.Fatalf("stopped restore: record %+v, %v", record, err)
				}

				wantState := "closed"
				if finish == "restore" {
					wantState = "open"
					if result, err := callSessionRestore(t, "--root", fixture.base, "demo"); err != nil || result.Outcome != "restored" || !dirExists(fixture.root) {
						t.Fatalf("second restore = %+v, %v", result, err)
					}
				} else {
					out, err := callSessionRemove("--root", fixture.base, "--json", "demo")
					if err != nil || decodeSessionRemoveResult(t, out).ArchivePath != archive {
						t.Fatalf("remove after a stopped restore: %v (%s)", err, out)
					}
					if _, err := os.Stat(archive); err != nil || dirExists(fixture.root) {
						t.Fatalf("remove moved the archive: %v", err)
					}
				}
				if record, err := team.ReadRecord(fixture.base, "demo"); err != nil || record.State != wantState {
					t.Fatalf("team record = %+v, %v; want %s", record, err, wantState)
				}
			})
		}
	}
}
