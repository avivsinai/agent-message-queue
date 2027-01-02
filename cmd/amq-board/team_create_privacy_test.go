package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestTeamCreatePlanFieldsClassifiedPrivate(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "board", "testdata", "usage_privacy_markers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reviewed struct {
		TeamCreatePlan map[string]bool `json:"team_create_plan"`
	}
	if err := json.Unmarshal(data, &reviewed); err != nil {
		t.Fatal(err)
	}
	typeOfPlan := reflect.TypeOf(teamCreatePlan{})
	jsonNames := map[string]string{
		"Version": "version", "Request": "request", "Repository": "repository", "Coordinator": "coordinator",
		"SessionRoot": "session_root", "SessionRootID": "session_root_id", "HubConfigSHA256": "hub_config_sha256",
		"Fleet": "-", "FleetData": "fleet_data", "FleetPath": "fleet_path", "Launcher": "launcher", "Created": "created",
		"SetupDigest": "setup_digest", "DeclarationFiles": "declaration_files", "DeclarationDirCreated": "declaration_dir_created", "SubjectDigest": "subject_digest", "LaunchGeneration": "launch_generation", "Choices": "choices", "Decisions": "decisions", "Mission": "mission", "ReplacesTeam": "replaces_team", "RepositoryID": "repository_id", "TrustToken": "trust_token", "TrustRequired": "trust_required",
	}
	for i := 0; i < typeOfPlan.NumField(); i++ {
		field := typeOfPlan.Field(i)
		if field.PkgPath != "" {
			continue
		}
		jsonName, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if jsonName != jsonNames[field.Name] {
			t.Errorf("teamCreatePlan.%s JSON key = %q, want %q", field.Name, jsonName, jsonNames[field.Name])
		}
		public, classified := reviewed.TeamCreatePlan[field.Name]
		if !classified {
			t.Errorf("unclassified teamCreatePlan field: %s", field.Name)
		} else if public {
			t.Errorf("teamCreatePlan.%s is classified public", field.Name)
		}
	}
	// Review finding: the saved Mission dialog hooks had no reviewed privacy marker.
	for _, path := range []string{"Repository.ProjectRoot", "Mission.DialogHooks"} {
		if public, classified := reviewed.TeamCreatePlan[path]; !classified || public {
			t.Errorf("teamCreatePlan.%s: classified=%t public=%t", path, classified, public)
		}
	}
	for path := range reviewed.TeamCreatePlan {
		root, _, _ := strings.Cut(path, ".")
		if _, ok := typeOfPlan.FieldByName(root); !ok {
			t.Errorf("stale teamCreatePlan privacy marker: %s", path)
		}
	}
}

func TestTeamNewCLIFieldsClassified(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "internal", "board", "testdata", "usage_privacy_markers.json"))
	if err != nil {
		t.Fatal(err)
	}
	var reviewed struct {
		Defaults map[string]bool `json:"team_defaults"`
		CLI      map[string]bool `json:"team_new_cli"`
	}
	if err := json.Unmarshal(data, &reviewed); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"Seats", "Launcher"} {
		if public, classified := reviewed.Defaults[field]; !classified || public {
			t.Errorf("team defaults field %s: classified=%t public=%t", field, classified, public)
		}
	}
	for _, test := range []struct {
		typeOf reflect.Type
		prefix string
	}{
		{typeOf: reflect.TypeOf(teamNewPreview{})},
		{typeOf: reflect.TypeOf(teamNewSeatPreview{}), prefix: "Seat."},
	} {
		for i := 0; i < test.typeOf.NumField(); i++ {
			field := test.typeOf.Field(i)
			if field.PkgPath != "" {
				continue
			}
			name := test.prefix + field.Name
			public, classified := reviewed.CLI[name]
			if !classified || public {
				t.Errorf("team new CLI field %s: classified=%t public=%t", name, classified, public)
			}
		}
	}
}

func teamPrivateValuePresent(data []byte, value string) bool {
	if value == "" {
		return false
	}
	encoded, _ := json.Marshal(value)
	for _, form := range []string{value, html.EscapeString(value), string(encoded[1 : len(encoded)-1])} {
		if bytes.Contains(data, []byte(form)) {
			return true
		}
	}
	return false
}

type teamPreflightErrorRunner struct{ execRunner }

func (teamPreflightErrorRunner) Run(_ context.Context, _ string, argv []string) ([]byte, error) {
	return nil, fmt.Errorf("preflight failed at %s", teamTestFlag(argv, "--fleet"))
}

// #2699 preview-path nit (https://github.com/avivsinai/agent-message-queue/pull/2699#issuecomment-7821311446):
// the temporary preflight fleet path never reaches the board log.
func TestTeamSetupPreflightScrubsTemporaryFleetPath(t *testing.T) {
	f := newTeamCreateTestEnvWithMode(t, "")
	f.env.Run = teamPreflightErrorRunner{}
	_, err := teamSetupPreflight(t.Context(), f.env, f.plan)
	if err == nil || strings.Contains(err.Error(), "amq-team-preflight-") || strings.Contains(err.Error(), "/fleet.json") {
		t.Fatalf("temporary fleet path reached preview error: %v", err)
	}
}

func assertTeamCreatePublicFaces(t *testing.T, plan teamCreatePlan, faces map[string][]byte) {
	t.Helper()
	if plan.SessionRoot == "" || plan.FleetPath == "" || plan.Repository.ProjectRoot == "" || len(plan.FleetData) == 0 {
		t.Fatal("saved team plan lacks the planted private values")
	}
	// Review finding: an empty dialog_hooks field let the public face skip privacy review.
	if len(plan.Mission.DialogHooks) == 0 {
		t.Fatal("saved team plan lacks the real dialog hook notice")
	}
	privateValues := map[string]string{
		"session root":             plan.SessionRoot,
		"fleet path":               plan.FleetPath,
		"project root":             plan.Repository.ProjectRoot,
		"fleet bytes":              string(plan.FleetData),
		"fleet JSON byte encoding": base64.StdEncoding.EncodeToString(plan.FleetData),
		"launch generation":        plan.LaunchGeneration,
	}
	privateKeys := []string{"session_root", "session_root_id", "fleet_data", "fleet_path", "project_root", "hub_config_sha256", "declaration_files", "declaration_dir_created", "launch_generation"}
	if len(faces) == 0 {
		t.Fatal("no public team faces collected")
	}
	for name, data := range faces {
		if len(data) == 0 {
			t.Errorf("%s returned no bytes", name)
		}
		for kind, value := range privateValues {
			if teamPrivateValuePresent(data, value) {
				t.Errorf("%s exposed the saved %s", name, kind)
			}
		}
		for _, key := range privateKeys {
			if teamPrivateValuePresent(data, `"`+key+`"`) {
				t.Errorf("%s embedded the private plan key %s", name, key)
			}
		}
	}
}

var (
	boardTestOnce sync.Once
	boardTestMu   sync.Mutex
	boardTestExe  string
	boardTestDir  string
	boardTestErr  error
)

// buildTeamBoardCLI returns the shared amq-board binary, built once per
// package. Uses the same sync.Once pattern as buildAMQTestBinary so a slow
// CI runner pays the go build cost only once.
func buildTeamBoardCLI(ctx context.Context) (string, []byte, error) {
	boardTestMu.Lock()
	defer boardTestMu.Unlock()
	boardTestOnce.Do(func() {
		if boardTestDir == "" {
			dir, err := os.MkdirTemp(os.Getenv("GOTMPDIR"), "amq-board-test-bin")
			if err != nil {
				boardTestErr = fmt.Errorf("board test binary dir: %w", err)
				return
			}
			boardTestDir = dir
		}
		name := "amq-board"
		if runtime.GOOS == "windows" {
			name = "amq-board.exe"
		}
		exe := filepath.Join(boardTestDir, name)
		err := testenv.BuildGoProgram(ctx, testenv.GoBuildOptions{
			Dir: amqBoardTestPackageDir(), Env: amqTestBuildCommandEnv(), Output: exe, Packages: []string{"."},
		})
		if ctxErr := ctx.Err(); ctxErr != nil {
			boardTestErr = fmt.Errorf("build board CLI: %w", ctxErr)
			return
		}
		if err != nil {
			boardTestErr = fmt.Errorf("build board CLI: %w", err)
			return
		}
		boardTestExe = exe
	})
	if boardTestErr != nil {
		return "", nil, boardTestErr
	}
	return boardTestExe, nil, nil
}

func teamBoardCLIFaces(ctx context.Context, t *testing.T, f teamRealCLIFixture) (map[string][]byte, error) {
	t.Helper()
	boardExe, output, err := buildTeamBoardCLI(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, output)
	}
	runner := f.env.Run.(execRunner)
	bin := t.TempDir()
	if err := os.Symlink(runner.amqExe, filepath.Join(bin, "amq")); err != nil {
		t.Fatal(err)
	}
	environ := []string{
		"HOME=" + os.Getenv("HOME"), "USERPROFILE=" + os.Getenv("USERPROFILE"),
		"SystemRoot=" + os.Getenv("SystemRoot"), "PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"AM_ROOT=" + f.base, "AMQ_NO_UPDATE_CHECK=1",
	}
	run := func(args ...string) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, boardExe, args...)
		cmd.Dir = f.base
		// Do not inherit an ambient base, child session, or root identity.
		cmd.Env = environ
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("amq-board %s: %v: %s", strings.Join(args, " "), err, output)
		}
		return output
	}
	faces := map[string][]byte{
		"cli/model.json": run("--json"),
		"cli/pane.json":  run("--pane-json"),
		"cli/page.html":  run("--html"),
	}
	for _, view := range board.ViewNames() {
		faces["cli/"+view+"/text"] = run("--view", view)
		faces["cli/"+view+"/json"] = run("--view", view, "--json")
	}
	return faces, nil
}

func teamServedFaces(t *testing.T, client *http.Client, serverURL, readToken string, live *board.Live) map[string][]byte {
	t.Helper()
	faces := map[string][]byte{}
	get := func(path string) []byte {
		t.Helper()
		response, err := client.Get(serverURL + "/" + readToken + "/" + path)
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(response.Body, 8<<20))
		_ = response.Body.Close()
		if readErr != nil {
			t.Fatal(readErr)
		}
		want := http.StatusOK
		if response.StatusCode != want {
			t.Fatalf("served %s: HTTP %d: %s", path, response.StatusCode, data)
		}
		return data
	}
	for _, path := range []string{"", "model.json", "pane.json"} {
		faces["served/"+path] = get(path)
	}
	live.Refresh(t.Context())
	live.Wait()
	faces["served/model-after-check.json"] = get("model.json")
	return faces
}

func collectTeamCreatePublicFaces(ctx context.Context, t *testing.T, f teamRealCLIFixture, client *http.Client, serverURL, readToken string, live *board.Live, responses map[string][]byte) (map[string][]byte, error) {
	t.Helper()
	faces := map[string][]byte{}
	for name, data := range responses {
		faces[name] = data
	}
	cliFaces, err := teamBoardCLIFaces(ctx, t, f)
	if err != nil {
		return nil, fmt.Errorf("collect CLI faces: %w", err)
	}
	for name, data := range cliFaces {
		faces[name] = data
	}
	for name, data := range teamServedFaces(t, client, serverURL, readToken, live) {
		faces[name] = data
	}
	return faces, nil
}
