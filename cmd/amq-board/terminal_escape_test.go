package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

func TestCommandOutputContainsNoProjectPathControls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix filenames and shell fixture")
	}
	for _, test := range []struct {
		name         string
		wantNewlines int
		run          func(*testing.T, string, string) string
	}{
		{
			name: "team preview repository and seat", wantNewlines: 16,
			// Review finding: the approval preview printed the project and seat folder arguments raw, allowing escapes and forged lines.
			run: func(t *testing.T, folder, _ string) string {
				var out bytes.Buffer
				err := printTeamNewPreview(&out, teamNewPreview{ProjectRoot: folder, Request: board.TeamCreateRequest{Repository: "demo"}, Seats: []teamNewSeatPreview{{
					Argv: []string{"agent", "--project", folder}, Wrapper: filepath.Join(folder, "wrapper"), Cwd: folder, Worktree: filepath.Join(folder, "worktree"),
				}}})
				if err != nil {
					t.Fatal(err)
				}
				return out.String()
			},
		},
		{
			name: "team new outside git",
			// Review finding: the non-Git refusal printed the canonical repository path raw.
			run: func(t *testing.T, folder, _ string) string {
				_, _, err := teamNewRepository(folder, "", nil)
				if err == nil {
					t.Fatal("teamNewRepository succeeded outside Git")
				}
				return err.Error()
			},
		},
		{
			name: "team new repository alias",
			// Review finding: an aliased team.roots entry printed its configured path and the Git worktree root raw.
			run: func(t *testing.T, folder, _ string) string {
				if output, err := exec.Command("git", "init", "-q", folder).CombinedOutput(); err != nil {
					t.Fatalf("git init: %v: %s", err, output)
				}
				alias := folder + "-alias"
				if err := os.Symlink(folder, alias); err != nil {
					t.Fatal(err)
				}
				_, _, err := teamNewRepository(folder, "", []board.TeamRepository{{Name: "other", ProjectRoot: alias}})
				if err == nil {
					t.Fatal("teamNewRepository accepted an aliased team.roots path")
				}
				return err.Error()
			},
		},
		{
			name: "team create repository changed",
			// Review finding: resuming a changed repository folder printed its saved project path raw.
			run: func(t *testing.T, folder, _ string) string {
				fixture, repository, request := teamNewPreviewFixture(t)
				repository.ProjectRoot = folder
				plan, err := makeTeamCreatePlan(request, repository, fixture.store, fixture.env.Now())
				if err != nil {
					t.Fatal(err)
				}
				raw, err := json.Marshal(plan)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.RemoveAll(folder); err != nil {
					t.Fatal(err)
				}
				_, err = decodeTeamCreatePlan(raw, request, fixture.store)
				if err == nil {
					t.Fatal("decodeTeamCreatePlan accepted a missing repository folder")
				}
				return err.Error()
			},
		},
		{
			name: "new board question", wantNewlines: 1,
			// Review finding: the new-board question and its result printed BaseRoot raw before owner approval.
			run: func(t *testing.T, folder, _ string) string {
				raw, err := json.Marshal(boardContext{Root: folder, RootID: "root", BaseRoot: folder, BaseRootID: "base"})
				if err != nil {
					t.Fatal(err)
				}
				env := board.Env{Run: ownerSendFunc(func([]string) ([]byte, error) { return raw, nil })}
				hooks := quietTeamNewHooks(t)
				hooks.tty = func(*teamNewInput, io.Writer) bool { return true }
				hooks.init = func(context.Context) int { return 0 }
				var out bytes.Buffer
				err = teamNewUpdateBoard(env, board.ErrBoardDirectoryMissing, true, newTeamNewInput(strings.NewReader("\n")), hooks, &out)
				if err != nil {
					t.Fatal(err)
				}
				return out.String()
			},
		},
		{
			name: "context config error",
			// Review finding: a config read error printed the working directory, pinned root, and wrapped path error raw.
			run: func(t *testing.T, folder, pinnedBase string) string {
				if err := os.WriteFile(filepath.Join(folder, ".amqrc"), []byte("{"), 0o600); err != nil {
					t.Fatal(err)
				}
				return contextErrorText(t, folder, pinnedBase)
			},
		},
		{
			name: "context queue mismatch",
			// Review finding: a queue mismatch printed the working directory and both queue roots raw.
			run: func(t *testing.T, folder, pinnedBase string) string {
				if err := os.WriteFile(filepath.Join(folder, ".amqrc"), []byte(`{"root":".agent-mail"}`), 0o600); err != nil {
					t.Fatal(err)
				}
				return contextErrorText(t, folder, pinnedBase)
			},
		},
		{
			name: "context git mismatch",
			// Review finding: a Git project mismatch printed the working directory and both project roots raw.
			run: func(t *testing.T, folder, pinnedBase string) string {
				for _, dir := range []string{folder, filepath.Dir(pinnedBase)} {
					if err := os.Mkdir(filepath.Join(dir, ".git"), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				return contextErrorText(t, folder, pinnedBase)
			},
		},
		{
			name: "context tracker mismatch",
			// Review finding: a tracker project mismatch printed the working directory and both project roots raw.
			run: func(t *testing.T, folder, pinnedBase string) string {
				if err := os.Mkdir(filepath.Join(folder, ".beads"), 0o700); err != nil {
					t.Fatal(err)
				}
				return contextErrorText(t, folder, pinnedBase)
			},
		},
		{
			name: "buffered child stderr",
			// Review finding: RunLimited copied a control character from the child's last stderr line into a terminal error.
			run: func(t *testing.T, folder, _ string) string {
				run := func(value string) string {
					_, err := (execRunner{}).Run(context.Background(), t.TempDir(), []string{"sh", "-c", `printf '%s' "$1" >&2; exit 1`, "sh", value})
					if err == nil {
						t.Fatal("child succeeded, want an error")
					}
					return err.Error()
				}
				return run(folder) + run(strings.ReplaceAll(folder, "\n", ""))
			},
		},
		{
			name: "streamed child stderr",
			// Review finding: RunStream copied a control character from the child's last stderr line into a terminal error.
			run: func(t *testing.T, folder, _ string) string {
				run := func(value string) string {
					err := (execRunner{}).RunStream(context.Background(), t.TempDir(), []string{"sh", "-c", `printf '%s' "$1" >&2; exit 1`, "sh", value}, 1<<20, func(r io.Reader) error {
						_, err := io.Copy(io.Discard, r)
						return err
					})
					if err == nil {
						t.Fatal("child succeeded, want an error")
					}
					return err.Error()
				}
				return run(folder) + run(strings.ReplaceAll(folder, "\n", ""))
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			folder := filepath.Join(root, "re\x1b[2J\npo")
			pinnedBase := filepath.Join(root, "pinned", ".agent-mail")
			for _, dir := range []string{folder, pinnedBase} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			output := test.run(t, folder, pinnedBase)
			if strings.Contains(output, "\x1b") {
				t.Fatalf("output contains a raw escape byte: %q", output)
			}
			if got := strings.Count(output, "\n"); got != test.wantNewlines {
				t.Fatalf("output contains %d newlines, want %d: %q", got, test.wantNewlines, output)
			}
		})
	}
}

func contextErrorText(t *testing.T, folder, pinnedBase string) string {
	t.Helper()
	err := verifyWorkingDirProject(folder, []string{"AM_BASE_ROOT=" + pinnedBase}, boardSelection{}, boardContext{BaseRoot: pinnedBase})
	if err == nil {
		t.Fatal("project check succeeded, want a mismatch error")
	}
	return err.Error()
}
