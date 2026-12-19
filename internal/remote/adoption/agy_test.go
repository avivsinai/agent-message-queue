package adoption

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/agyidentity"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
)

const (
	agyFixtureID  = "11111111-1111-4111-8111-111111111111"
	agyFixtureCwd = "/tmp/agy-redacted------------------"
)

// https://github.com/avivsinai/agent-message-queue/pull/2702#issuecomment-7823552190: a real WAL DB without sidecars failed read-only open, and field 3 was misread as a parent link.
func TestAgyRealFixtureProof(t *testing.T) {
	db, transcript := agyFixturePaths(t)
	assertAgyFixtureHash(t, db, "c4dae77c5ab60745f2ea71dc34c9927a254bbe928b485e36bc85ce6f86d3dd94")
	assertAgyFixtureHash(t, transcript, "a481ed7f0650a8f9a0a00c1cb680ca686b56fbd8d6ab6707556b42a63cf6a7f3")
	proof, err := readAgyConversationProof(context.Background(), db, transcript, agyFixtureID)
	if err != nil {
		t.Fatal(err)
	}
	if proof.Cwd != agyFixtureCwd || !proof.Complete {
		t.Fatalf("real agy proof = %+v", proof)
	}
	for _, sidecar := range []string{db + "-wal", db + "-shm"} {
		if _, err := os.Lstat(sidecar); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("inspector created provider sidecar %s", sidecar)
		}
	}
}

func TestAgyWorkspaceMetadataRefusals(t *testing.T) {
	db, _ := agyFixturePaths(t)
	metadata, err := readAgyMetadata(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	otherWorkspace := bytes.Clone(metadata)
	oldURI := []byte("file:///tmp/agy-redacted")
	newURI := []byte("file:///tmp/agy-redactee")
	index := bytes.LastIndex(otherWorkspace, oldURI)
	if index < 0 || len(oldURI) != len(newURI) {
		t.Fatal("real fixture workspace sentinel missing")
	}
	copy(otherWorkspace[index:index+len(oldURI)], newURI)

	corruptTail := bytes.Clone(metadata)
	corruptTail[len(corruptTail)-1] = 0x80

	subagent := bytes.Clone(metadata)
	otherID := []byte("22222222-2222-4222-8222-222222222222")
	parentFound := false
	if err := walkAgyProtobuf(subagent, func(field int, wire int, value []byte) error {
		if !parentFound && (field == 5 || field == 6) && wire == 2 && len(value) == len(otherID) {
			copy(value, otherID)
			parentFound = true
		}
		return nil
	}); err != nil || !parentFound {
		t.Fatalf("real fixture parent link missing: %v", err)
	}

	for _, tc := range []struct {
		name     string
		metadata []byte
		code     string
	}{
		{name: "corrupt protobuf", metadata: []byte{0x0a, 0x80}, code: launch.NativeAdoptionSourceUnreadable},
		{name: "corrupt tail", metadata: corruptTail, code: launch.NativeAdoptionSourceUnreadable},
		{name: "multi workspace", metadata: otherWorkspace, code: launch.NativeAdoptionCwdMismatch},
		{name: "subagent", metadata: subagent, code: launch.NativeAdoptionSourceIncomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseAgyWorkspaceMetadata(tc.metadata, agyFixtureID)
			assertNativeRefusalCode(t, err, tc.code)
		})
	}
}

func TestAgyWorkspaceMetadataFieldShapes(t *testing.T) {
	field := func(number int, value []byte) []byte {
		encoded := binary.AppendUvarint(nil, uint64(number<<3|2))
		encoded = binary.AppendUvarint(encoded, uint64(len(value)))
		return append(encoded, value...)
	}
	type workspaceRow struct {
		primary   string
		secondary *string
	}
	metadata := func(rows ...workspaceRow) []byte {
		var encoded []byte
		for _, row := range rows {
			nested := field(1, []byte(row.primary))
			if row.secondary != nil {
				nested = append(nested, field(2, []byte(*row.secondary))...)
			}
			nested = append(nested, field(3, []byte("opaque-non-uri"))...)
			nested = append(nested, field(4, []byte("opaque-metadata"))...)
			encoded = append(encoded, field(1, nested)...)
			encoded = append(encoded, field(7, []byte(row.primary))...)
		}
		return encoded
	}
	primary := "file:///tmp/agy-workspace-a"

	t.Run("field two is optional", func(t *testing.T) {
		cwd, err := parseAgyWorkspaceMetadata(metadata(workspaceRow{primary: primary}), agyFixtureID)
		if err != nil {
			t.Fatal(err)
		}
		if cwd != "/tmp/agy-workspace-a" {
			t.Fatalf("adopted cwd = %q", cwd)
		}
	})

	t.Run("field two must equal field one", func(t *testing.T) {
		secondary := primary + "/."
		_, err := parseAgyWorkspaceMetadata(metadata(workspaceRow{primary: primary, secondary: &secondary}), agyFixtureID)
		assertNativeRefusalCode(t, err, launch.NativeAdoptionCwdMismatch)
	})

	t.Run("different rows are more than one workspace", func(t *testing.T) {
		_, err := parseAgyWorkspaceMetadata(metadata(
			workspaceRow{primary: primary},
			workspaceRow{primary: "file:///tmp/agy-workspace-b"},
		), agyFixtureID)
		assertNativeRefusalCode(t, err, launch.NativeAdoptionCwdMismatch)
	})
}

func TestAgyInspectorRejectsMismatchedCwd(t *testing.T) {
	inspector, request := newAgyInspectorFixture(t, time.Now().Add(time.Hour))
	err := inspector.InspectNativeConversation(context.Background(), request)
	assertNativeRefusalCode(t, err, launch.NativeAdoptionCwdMismatch)
}

func TestAgyTranscriptRefusesIncompleteFinalTurn(t *testing.T) {
	_, transcript := agyFixturePaths(t)
	raw, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSpace(raw), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("real transcript rows = %d", len(lines))
	}
	generic := bytes.Replace(lines[1], []byte(`"type":"PLANNER_RESPONSE"`), []byte(`"type":"GENERIC"`), 1)
	genericNonDone := bytes.Replace(bytes.Clone(generic), []byte(`"status":"DONE"`), []byte(`"status":"ERROR"`), 1)
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{name: "later user step", raw: append(append(bytes.Clone(lines[1]), '\n'), lines[0]...)},
		{name: "non done model", raw: bytes.Replace(lines[1], []byte(`"status":"DONE"`), []byte(`"status":"ERROR"`), 1)},
		{name: "non done generic", raw: genericNonDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "transcript.jsonl")
			if err := os.WriteFile(path, append(tc.raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := readAgyTranscriptCompletion(context.Background(), path)
			assertNativeRefusalCode(t, err, launch.NativeAdoptionSourceIncomplete)
		})
	}
}

// https://github.com/avivsinai/agent-message-queue/pull/2702#issuecomment-7823552190: real completed turns also end with MODEL/GENERIC/DONE.
func TestAgyTranscriptAcceptsGenericDone(t *testing.T) {
	_, transcript := agyFixturePaths(t)
	raw, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte(`"type":"PLANNER_RESPONSE"`), []byte(`"type":"GENERIC"`), 1)
	path := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	complete, err := readAgyTranscriptCompletion(context.Background(), path)
	if err != nil || !complete {
		t.Fatalf("GENERIC / DONE completion = %v, %v", complete, err)
	}
}

// https://github.com/avivsinai/agent-message-queue/pull/2702#issuecomment-7823552190: sqlite3 was a fixed path instead of PATH lookup.
func TestAgyMetadataRequiresSQLiteOnPATH(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	db, _ := agyFixturePaths(t)
	_, err := readAgyMetadata(context.Background(), db)
	assertNativeRefusalCode(t, err, launch.NativeAdoptionSourceUnreadable)
	if !strings.Contains(err.Error(), "sqlite3 is required on PATH for agy native adoption") {
		t.Fatalf("missing sqlite3 refusal = %v", err)
	}
}

// https://github.com/avivsinai/agent-message-queue/pull/2702#issuecomment-7823552190: sqlite3 stderr was dropped from the refusal.
func TestAgyMetadataReportsSQLiteStderr(t *testing.T) {
	sourceDB, _ := agyFixturePaths(t)
	raw, err := os.ReadFile(sourceDB)
	if err != nil {
		t.Fatal(err)
	}
	copy(raw[:16], []byte("not a sqlite db!"))
	db := filepath.Join(t.TempDir(), agyFixtureID+".db")
	if err := os.WriteFile(db, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = readAgyMetadata(context.Background(), db)
	assertNativeRefusalCode(t, err, launch.NativeAdoptionSourceUnreadable)
	if !strings.Contains(err.Error(), "file is not a database") {
		t.Fatalf("sqlite3 stderr missing from refusal: %v", err)
	}
}

func TestAgyMetadataReadsCommittedWALThroughPrivateCopy(t *testing.T) {
	sourceDB, _ := agyFixturePaths(t)
	raw, err := os.ReadFile(sourceDB)
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(t.TempDir(), agyFixtureID+".db")
	if err := os.WriteFile(db, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := readAgyMetadata(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	oldURI := []byte("file:///tmp/agy-redacted")
	newURI := []byte("file:///tmp/agy-redactee")
	updated := bytes.ReplaceAll(metadata, oldURI, newURI)
	if bytes.Equal(updated, metadata) {
		t.Fatal("workspace sentinel missing")
	}
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sqlite, db)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = stdin.Close()
			_ = cmd.Wait()
		}
	}()
	if _, err := fmt.Fprintf(stdin, "PRAGMA journal_mode=WAL;\nPRAGMA wal_autocheckpoint=0;\nUPDATE trajectory_metadata_blob SET data=X'%s' WHERE id='main';\nSELECT 'READY';\n", hex.EncodeToString(updated)); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	ready := false
	for scanner.Scan() {
		if scanner.Text() == "READY" {
			ready = true
			break
		}
	}
	if !ready {
		t.Fatalf("WAL writer not ready: %s", stderr.String())
	}
	if info, err := os.Stat(db + "-wal"); err != nil || info.Size() == 0 {
		t.Fatalf("committed WAL = %v, %v", info, err)
	}
	fromWAL, err := readAgyMetadata(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	cwd, err := parseAgyWorkspaceMetadata(fromWAL, agyFixtureID)
	if err != nil {
		t.Fatal(err)
	}
	if cwd != "/tmp/agy-redactee------------------" {
		t.Fatalf("WAL workspace = %q", cwd)
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	finished = true
}

func TestAgyProcessScanRecognizesNativeProvider(t *testing.T) {
	inspect := piProcessInspection{
		executable: func(pid int) (string, error) {
			return "/opt/homebrew/Caskroom/antigravity-cli/1.5.32,6473668667244544/antigravity", nil
		},
		args:   func(int) ([]string, error) { return nil, nil },
		gone:   func(int) bool { return false },
		kernel: func(int) (bool, error) { return false, nil },
	}
	processes, err := scanProviderProcesses("42\n", 7, launch.AgyProvider, inspect)
	if err != nil || len(processes) != 1 || processes[0].PID != 42 {
		t.Fatalf("agy process scan = %#v, %v", processes, err)
	}
}

func TestAgyInspectorAcceptsRealPreviousBootConversation(t *testing.T) {
	boot := time.Now().Add(time.Hour)
	inspector, request := newAgyInspectorFixture(t, boot)
	rewriteAgyInspectorFixtureCwd(t, request, boot)
	if err := inspector.InspectNativeConversation(context.Background(), request); err != nil {
		t.Fatal(err)
	}
}

func TestAgyInspectorRefusesCurrentBootAndLiveOwner(t *testing.T) {
	t.Run("current boot", func(t *testing.T) {
		boot := time.Now()
		inspector, request := newAgyInspectorFixture(t, boot)
		db := filepath.Join(request.EnvOverlay["ANTIGRAVITY_APP_DATA_DIR"], "conversations", agyFixtureID+".db")
		if err := os.Chtimes(db, boot.Add(time.Hour), boot.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		err := inspector.InspectNativeConversation(context.Background(), request)
		assertNativeRefusalCode(t, err, AgyAdoptionRequiresPreviousBoot)
	})
	t.Run("live agy", func(t *testing.T) {
		inspector, request := newAgyInspectorFixture(t, time.Now().Add(time.Hour))
		inspector.processes = func(context.Context) ([]providerProcess, error) { return []providerProcess{{PID: 42}}, nil }
		err := inspector.InspectNativeConversation(context.Background(), request)
		assertNativeRefusalCode(t, err, AgyAdoptionConversationInUse)
	})
}

func TestAgyInspectorRefusesRollbackJournal(t *testing.T) {
	inspector, request := newAgyInspectorFixture(t, time.Now().Add(time.Hour))
	db := filepath.Join(request.EnvOverlay["ANTIGRAVITY_APP_DATA_DIR"], "conversations", agyFixtureID+".db")
	if err := os.WriteFile(db+"-journal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := inspector.InspectNativeConversation(context.Background(), request)
	assertNativeRefusalCode(t, err, launch.NativeAdoptionSourceUnverified)
}

func TestAgyInspectorRefusesUnverifiedVersion(t *testing.T) {
	inspector := &agyInspector{}
	err := inspector.InspectNativeConversation(context.Background(), launch.NativeConversationInspection{
		Root: &fsq.DeliveryRoot{}, Handle: "worker", ProjectRoot: "/tmp", LaunchNonce: "nonce",
		Conversation: launch.ConversationIdentity{Provider: launch.AgyProvider, ID: agyFixtureID}, ProviderVersion: "1.5.31",
	})
	assertNativeRefusalCode(t, err, launch.NativeAdoptionSourceIncomplete)
}

func TestAgyInspectorRechecksSourcesAfterProcessScan(t *testing.T) {
	boot := time.Now().Add(time.Hour)
	inspector, request := newAgyInspectorFixture(t, boot)
	rewriteAgyInspectorFixtureCwd(t, request, boot)
	transcript := agyidentity.TranscriptPath(request.EnvOverlay["ANTIGRAVITY_APP_DATA_DIR"], agyFixtureID)
	calls := 0
	inspector.processes = func(context.Context) ([]providerProcess, error) {
		calls++
		if calls == 2 {
			file, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.WriteString(" "); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
		return nil, nil
	}
	err := inspector.InspectNativeConversation(context.Background(), request)
	assertNativeRefusalCode(t, err, launch.NativeAdoptionSourceUnverified)
}

func newAgyInspectorFixture(t *testing.T, boot time.Time) (*agyInspector, launch.NativeConversationInspection) {
	t.Helper()
	appData := t.TempDir()
	sourceDB, sourceTranscript := agyFixturePaths(t)
	db := filepath.Join(appData, "conversations", agyFixtureID+".db")
	transcript := agyidentity.TranscriptPath(appData, agyFixtureID)
	for _, pair := range [][2]string{{sourceDB, db}, {sourceTranscript, transcript}} {
		raw, err := os.ReadFile(pair[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(pair[1]), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pair[1], raw, 0o600); err != nil {
			t.Fatal(err)
		}
		old := boot.Add(-time.Hour)
		if err := os.Chtimes(pair[1], old, old); err != nil {
			t.Fatal(err)
		}
	}
	cwd := ""
	for index := 0; index < 100000; index++ {
		candidate := fmt.Sprintf("/tmp/agy40-%024d", index)
		err := os.Mkdir(candidate, 0o700)
		if err == nil {
			cwd = candidate
			break
		}
		if !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
	}
	if cwd == "" {
		t.Fatal("no unique test cwd")
	}
	t.Cleanup(func() { _ = os.RemoveAll(cwd) })
	if len(cwd) != len(agyFixtureCwd) {
		t.Fatalf("test cwd length = %d, want %d", len(cwd), len(agyFixtureCwd))
	}
	resolvedCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	cwdIdentity, err := fsq.StableTreeIdentity(resolvedCwd)
	if err != nil {
		t.Fatal(err)
	}
	inspector := &agyInspector{
		home: func() (string, error) { return appData, nil }, bootTime: func() (time.Time, error) { return boot, nil },
		processes: func(context.Context) ([]providerProcess, error) { return nil, nil },
	}
	return inspector, launch.NativeConversationInspection{
		Root: &fsq.DeliveryRoot{}, Handle: "worker", Conversation: launch.ConversationIdentity{Provider: launch.AgyProvider, ID: agyFixtureID},
		ProjectRoot: resolvedCwd, Cwd: cwd, CwdIdentity: cwdIdentity, LaunchNonce: "nonce", ProviderVersion: launch.AgyAdoptionVerifiedVersion,
		EnvOverlay: map[string]string{"ANTIGRAVITY_APP_DATA_DIR": appData},
	}
}

func rewriteAgyInspectorFixtureCwd(t *testing.T, request launch.NativeConversationInspection, boot time.Time) {
	t.Helper()
	db := filepath.Join(request.EnvOverlay["ANTIGRAVITY_APP_DATA_DIR"], "conversations", agyFixtureID+".db")
	metadata, err := readAgyMetadata(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	updated := bytes.ReplaceAll(metadata, []byte("file://"+agyFixtureCwd), []byte("file://"+request.Cwd))
	if bytes.Equal(updated, metadata) {
		t.Fatal("workspace URI sentinel missing")
	}
	sqlite, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(sqlite, db,
		fmt.Sprintf("UPDATE trajectory_metadata_blob SET data=X'%s' WHERE id='main';", hex.EncodeToString(updated))).CombinedOutput(); err != nil {
		t.Fatalf("rewrite test workspace URI: %v: %s", err, out)
	}
	old := boot.Add(-time.Hour)
	if err := os.Chtimes(db, old, old); err != nil {
		t.Fatal(err)
	}
}

func agyFixturePaths(t *testing.T) (string, string) {
	t.Helper()
	root := filepath.Join("testdata", "agy-1.5.32")
	return filepath.Join(root, "conversations", agyFixtureID+".db"),
		filepath.Join(root, "brain", agyFixtureID, ".system_generated", "logs", "transcript.jsonl")
}

func assertAgyFixtureHash(t *testing.T, path, want string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := sha256.Sum256(raw)
	if hex.EncodeToString(got[:]) != want {
		t.Fatalf("fixture %s SHA-256 = %x", path, got)
	}
}

func assertNativeRefusalCode(t *testing.T, err error, code string) {
	t.Helper()
	var refusal *launch.NativeConversationRefusalError
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Fatalf("refusal = %v, want code %s", err, code)
	}
}
