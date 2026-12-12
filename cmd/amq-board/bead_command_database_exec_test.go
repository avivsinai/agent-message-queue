package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
)

// The printed command's directory is derived from the AMQ root, which may be
// outside the project. Sync must not authorize bd unless that directory
// resolves to the same database acquisition.
func TestBeadCommandsRequireMatchingSyncDirectory(t *testing.T) {
	buildAMQTestBinary()
	bin := t.TempDir()
	boardExe := filepath.Join(bin, "amq-board")
	build := exec.Command("go", "build", "-o", boardExe, ".")
	build.Dir = amqBoardTestPackageDir()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build amq-board: %v\n%s", err, out)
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
		name         string
		externalRoot bool
	}{
		{name: "project root"},
		{name: "external root", externalRoot: true},
	} {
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
			root := filepath.Join(project, ".agent-mail")
			configuredRoot := ".agent-mail"
			if tc.externalRoot {
				root = filepath.Join(work, "shared", "q")
				configuredRoot = root
				otherBeads := filepath.Join(work, "shared", ".beads")
				if err := os.MkdirAll(otherBeads, 0o700); err != nil {
					t.Fatal(err)
				}
				for file, body := range map[string][]byte{"beads.db": {}, "issues.json": []byte(`[]`)} {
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
			run("git", "init", "-q", ".")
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
			var model struct {
				Columns []struct {
					Cards []struct {
						ID      string         `json:"id"`
						Refs    []board.Ref    `json:"refs"`
						Marks   []string       `json:"marks"`
						Actions []board.Action `json:"actions"`
					} `json:"cards"`
				} `json:"columns"`
			}
			if err := json.Unmarshal(raw, &model); err != nil {
				t.Fatalf("decode model: %v", err)
			}
			var card *struct {
				ID      string         `json:"id"`
				Refs    []board.Ref    `json:"refs"`
				Marks   []string       `json:"marks"`
				Actions []board.Action `json:"actions"`
			}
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
			if tc.externalRoot {
				if len(card.Actions) != 0 || !strings.Contains(strings.Join(card.Marks, "\n"), "bead database is not verified for this project") {
					t.Fatalf("external root authorized bead commands: actions=%+v marks=%v", card.Actions, card.Marks)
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
