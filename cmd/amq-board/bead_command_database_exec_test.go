package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// The printed command's directory is derived from the AMQ root, which may be
// outside the project. Sync must not authorize bd unless that directory
// resolves to the same database acquisition.
func TestBeadCommandsRequireMatchingSyncDirectoryForProjectRoot(t *testing.T) {
	testBeadCommandsRequireMatchingSyncDirectory(t)
}

func TestBeadCommandsRequireMatchingSyncDirectoryForExternalRoot(t *testing.T) {
	testBeadCommandsRequireMatchingSyncDirectory(t)
}

func TestBeadCommandsRequireMatchingSyncDirectoryForHostileSync(t *testing.T) {
	testBeadCommandsRequireMatchingSyncDirectory(t)
}

func testBeadCommandsRequireMatchingSyncDirectory(t *testing.T) {
	selected := map[string]string{"TestBeadCommandsRequireMatchingSyncDirectoryForProjectRoot": "project root", "TestBeadCommandsRequireMatchingSyncDirectoryForExternalRoot": "external root", "TestBeadCommandsRequireMatchingSyncDirectoryForHostileSync": "hostile sync beads environment"}[t.Name()]
	buildAMQTestBinary()
	bin := t.TempDir()
	boardExe, _, err := buildTeamBoardCLI(t.Context(), t)
	if err != nil {
		t.Fatalf("build amq-board: %v", err)
	}
	wrapper := "#!/bin/sh\nexec '" + strings.ReplaceAll(amqTestExe, "'", "'\\''") + "' \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "amq"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	bd := `#!/bin/sh
find_dir() {
  if [ -n "${BEADS_DIR:-}" ]; then printf '%s\n' "$BEADS_DIR"; return 0; fi
  d=$(pwd -P)
  while :; do
    if [ -d "$d/.beads" ]; then printf '%s\n' "$d/.beads"; return 0; fi
    [ "$d" = "/" ] && return 1
    d=$(dirname "$d")
  done
}
case "$*" in
  *" where --json"*) dir=$(find_dir) || exit 1; printf '{"path":"%s"}\n' "$dir"; exit 0;;
  *" info --json"*) dir=$(find_dir) || exit 1; printf '{"database_path":"%s/beads.db"}\n' "$dir"; exit 0;;
  *" list --json --all --limit 0"*) dir=$(find_dir) || exit 1; cat "$dir/issues.json"; exit 0;;
  *" list --all --id "*) printf '[]\n'; exit 0;;
esac
printf 'RUN cwd=%s db=%s\n' "$(pwd -P)" "$(find_dir)" >> "$FAKEBD_LOG"
printf 'actor=%s\n' "${AM_ME-}" >> "$FAKEBD_LOG"
`
	if err := os.WriteFile(filepath.Join(bin, "bd"), []byte(bd), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name                      string
		externalRoot, hostileSync bool
	}{
		{name: "project root"},
		{name: "external root", externalRoot: true},
		{name: "hostile sync beads environment", hostileSync: true},
	} {
		if tc.name != selected {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			work := t.TempDir()
			home := filepath.Join(work, "home")
			project := filepath.Join(work, "proj")
			beads := filepath.Join(project, ".beads")
			for _, dir := range []string{home, beads} {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{filepath.Join(beads, "beads.db"), filepath.Join(beads, "issues.json")} {
				body := []byte{}
				if filepath.Base(file) == "issues.json" {
					body = []byte(`[{"id":"demo-r1","title":"Ready","status":"open","priority":1,"issue_type":"task"}]`)
				}
				if err := os.WriteFile(file, body, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			configuredRoot := ".agent-mail"
			if tc.externalRoot {
				configuredRoot = filepath.Join(work, "shared", "q")
			}
			otherBeads := filepath.Join(work, "shared", ".beads")
			if tc.externalRoot || tc.hostileSync {
				if err := os.MkdirAll(otherBeads, 0o700); err != nil {
					t.Fatal(err)
				}
				for file, body := range map[string][]byte{"beads.db": {}, "issues.json": []byte(`[{"id":"demo-r1","title":"Ready","status":"open","priority":1,"issue_type":"task"}]`)} {
					if err := os.WriteFile(filepath.Join(otherBeads, file), body, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			env := []string{
				"HOME=" + home, "USERPROFILE=" + home,
				"PATH=" + bin + ":/usr/bin:/bin", "AMQ_NO_UPDATE_CHECK=1",
				"FAKEBD_LOG=" + filepath.Join(work, "bd.log"),
			}
			if tc.hostileSync {
				env = append(env, "BEADS_DIR="+otherBeads, "BEADS_DB="+filepath.Join(otherBeads, "beads.db"))
			}
			run := func(name string, args ...string) []byte {
				t.Helper()
				cmd := exec.Command(name, args...)
				cmd.Dir, cmd.Env = project, env
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%s %v: %v\n%s", name, args, err, out)
				}
				return out
			}
			run(filepath.Join(bin, "amq"), "init", "--root", configuredRoot, "--agents", "builder,lead")
			rawConfig, err := json.Marshal(map[string]string{"root": configuredRoot})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(project, ".amqrc"), rawConfig, 0o600); err != nil {
				t.Fatal(err)
			}
			run(boardExe, "sync", "--init")
			raw := run(boardExe, "--json")
			var model board.Model
			if err := json.Unmarshal(raw, &model); err != nil {
				t.Fatalf("decode model: %v", err)
			}
			var card *board.Card
			for ci := range model.Columns {
				for cj := range model.Columns[ci].Cards {
					candidate := &model.Columns[ci].Cards[cj]
					for _, ref := range candidate.Refs {
						if ref.Kind == board.RefBead && ref.ID == "demo-r1" {
							card = candidate
						}
					}
				}
			}
			if card == nil {
				t.Fatal("bead card is missing")
			}
			if tc.externalRoot || tc.hostileSync {
				if len(card.Actions) != 0 || !strings.Contains(strings.Join(card.Marks, "\n"), "bead database is not verified for this project") {
					t.Fatalf("%s authorized bead commands: actions=%+v marks=%v", tc.name, card.Actions, card.Marks)
				}
				for _, source := range model.Sources {
					if source.Name == "beads" && source.Detail != "beads command directory does not resolve to the acquired database" {
						t.Fatalf("%s public detail = %q", tc.name, source.Detail)
					}
				}
				return
			}
			var claim *board.Action
			for i := range card.Actions {
				if card.Actions[i].Label == "claim bead" {
					claim = &card.Actions[i]
				}
				if strings.Contains(card.Actions[i].Command, project) {
					t.Fatalf("action exposes the project path: %+v", card.Actions[i])
				}
			}
			if claim == nil {
				t.Fatalf("normal project has no claim action: %+v", card)
			}
			cmd := exec.Command("/bin/sh", "-c", claim.Command)
			cmd.Dir = project
			cmd.Env = append(append([]string(nil), env...), "AM_ME=builder")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("normal claim failed: %v\n%s", err, out)
			}
			log, err := os.ReadFile(filepath.Join(work, "bd.log"))
			if err != nil {
				t.Fatal(err)
			}
			canonicalProject, err := filepath.EvalSymlinks(project)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(log), "cwd="+canonicalProject+" db="+filepath.Join(canonicalProject, ".beads")+"\n") || !strings.Contains(string(log), "actor=builder\n") {
				t.Fatalf("claim selected the wrong database or actor:\n%s", log)
			}
		})
	}
}

func TestBeadCommandDatabaseCheckStopsBlockedInfo(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "bd"), []byte("#!/bin/sh\nsleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	baseRoot := filepath.Join(t.TempDir(), "shared", "q")
	if err := os.MkdirAll(filepath.Dir(baseRoot), 0o700); err != nil {
		t.Fatal(err)
	}
	results := []board.NamedResult{{Name: "beads", Result: board.Result{Status: board.StatusOK, Namespace: "/acquired/beads.db"}}}
	started := time.Now()
	verifyBeadCommandDatabase(context.Background(), execRunner{}, baseRoot, results, 50*time.Millisecond)
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("blocked bd info returned after %s", elapsed)
	}
	result := results[0].Result
	if result.Status != board.StatusDegraded || !result.ReadFailed || result.Detail != "beads command directory does not resolve to the acquired database" {
		t.Fatalf("blocked bd info result = %+v, want fixed refusal", result)
	}
}
