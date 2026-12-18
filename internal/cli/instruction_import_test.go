package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

func cliImportLegacyID(number int) string {
	return "OR-" + strconv.Itoa(number)
}

func writeCLIImportBundle(t *testing.T) (string, string) {
	t.Helper()
	raw := `{"source":true}`
	bundle := instruction.ImportBundle{
		Schema: instruction.ImportSchemaV2,
		Source: instruction.ImportSource{System: "example", Snapshot: "source-1", ExportedAt: "2026-01-02T03:04:05Z"},
		Records: []instruction.ImportRecord{{
			Kind: instruction.ImportKindOwnerRecord, LegacyID: cliImportLegacyID(9001), Number: 9001,
			CreatedAt: "2026-01-01T00:00:00Z", RecordKind: instruction.TypeInstruction, State: instruction.StateOpen,
			Words: "exact imported words", SourceRecord: raw, SourceRecordSHA256: instruction.Digest(raw),
		}},
	}
	data, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path, instruction.Digest(string(data))
}

func newCLIImportRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	configureSendTestRoot(t, root, "user")
	return root
}

func TestInstructionImportDryRunIsOwnerVisibleAndWritesNothing(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIImportRoot(t)
	bundle, digest := writeCLIImportBundle(t)
	before := cliImportFileList(t, root)
	stdout, stderr := captureOutput(t, func() error {
		return runInstruction([]string{"import", "--root", root, "--from", bundle, "--expect-sha256", digest, "--dry-run", "--json"})
	})
	if stderr != "" {
		t.Fatalf("dry-run stderr = %q", stderr)
	}
	var result struct {
		Counts            map[string]int `json:"counts"`
		NativeSideEffects int            `json:"native_side_effects"`
		Records           []struct {
			LegacyID    string `json:"legacy_id"`
			CanonicalID string `json:"canonical_id"`
			Words       string `json:"words"`
		} `json:"records"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatalf("dry-run JSON = %q: %v", stdout, err)
	}
	if result.Counts["created"] != 1 || result.NativeSideEffects != 0 || len(result.Records) != 1 ||
		result.Records[0].LegacyID != cliImportLegacyID(9001) || result.Records[0].Words != "exact imported words" || !strings.Contains(result.Records[0].CanonicalID, "_import_") {
		t.Fatalf("dry-run result = %#v", result)
	}
	if after := cliImportFileList(t, root); after != before {
		t.Fatalf("dry-run changed root:\nbefore %s\nafter %s", before, after)
	}
}

func TestInstructionImportDryRunRequiresReservedOwner(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	root := newCLIImportRoot(t)
	bundle, digest := writeCLIImportBundle(t)
	before := cliImportFileList(t, root)
	stdout, _ := captureOutput(t, func() error {
		err := runInstruction([]string{"import", "--root", root, "--me", "synthetic-seat", "--from", bundle,
			"--expect-sha256", digest, "--dry-run", "--json"})
		if GetExitCode(err) != ExitUsage {
			t.Fatalf("non-owner dry-run error = %v", err)
		}
		return err
	})
	if stdout != "" {
		t.Fatalf("non-owner dry-run exposed plan: %q", stdout)
	}
	if after := cliImportFileList(t, root); after != before {
		t.Fatalf("non-owner dry-run changed root:\nbefore %s\nafter %s", before, after)
	}
}

func TestInstructionImportCommitsHistoryAndAliases(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIImportRoot(t)
	bundle, digest := writeCLIImportBundle(t)
	var runErr error
	stdout, stderr := captureOutput(t, func() error {
		runErr = runInstruction([]string{"import", "--root", rootPath, "--from", bundle, "--expect-sha256", digest, "--json"})
		return runErr
	})
	if runErr != nil {
		t.Fatalf("import: %v, stderr = %q", runErr, stderr)
	}
	var result struct {
		DryRun  bool           `json:"dry_run"`
		Counts  map[string]int `json:"counts"`
		Records []struct {
			CanonicalID string `json:"canonical_id"`
		} `json:"records"`
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil || result.DryRun || result.Counts["created"] != 1 || len(result.Records) != 1 {
		t.Fatalf("import result = %s, %v", stdout, err)
	}
	root := reopenCLIImportRoot(t, rootPath)
	index, err := displayid.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	target := displayid.Target{Root: "base", ID: result.Records[0].CanonicalID}
	if alias, found := index.Lookup(displayid.KindOwnerRecord, target); !found || alias != fmt.Sprintf("OR-%04d", 9001) {
		t.Fatalf("import alias = %q, %v", alias, found)
	}
	before := cliImportFileList(t, rootPath)
	_, stderr = captureOutput(t, func() error {
		runErr = runInstruction([]string{"import", "--root", rootPath, "--from", bundle, "--expect-sha256", digest, "--json"})
		return runErr
	})
	if runErr != nil {
		t.Fatalf("idempotent import: %v, stderr = %q", runErr, stderr)
	}
	if after := cliImportFileList(t, rootPath); after != before {
		t.Fatalf("idempotent import changed files:\nbefore %s\nafter %s", before, after)
	}
	sent := runSendJSONForTest(t, "--root", rootPath, "--me", "user", "--to", "user", "--allow-self",
		"--kind", "todo", "--body", "native after import", "--json")
	stdout, _, err = runDisplayInstruction(t, "show", fmt.Sprintf("OR-%04d", 9002), "--root", rootPath, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var show struct {
		Record struct {
			MessageID string `json:"message_id"`
		} `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &show); err != nil || show.Record.MessageID != sent["id"] {
		t.Fatalf("native after import = %s, %v", stdout, err)
	}
}

func TestInstructionImportCleanupKeepsPinnedHistory(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	rootPath := newCLIImportRoot(t)
	identity, err := fsq.SnapshotDeliveryRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(rootPath, identity)
	if err != nil {
		t.Fatal(err)
	}
	bundle := instruction.ImportBundle{
		Schema: instruction.ImportSchemaV2,
		Source: instruction.ImportSource{System: "example", Snapshot: "source-1", ExportedAt: "2026-01-02T03:04:05Z"},
		Records: []instruction.ImportRecord{{
			Kind: instruction.ImportKindOwnerRecord, LegacyID: cliImportLegacyID(9001), Number: 9001,
			CreatedAt: "2026-01-01T00:00:00Z", RecordKind: instruction.TypeInstruction, State: instruction.StateOpen,
			Words: "keep this history", SourceRecord: `{"source":true}`, SourceRecordSHA256: instruction.Digest(`{"source":true}`),
		}},
	}
	plan, err := instruction.PlanImport(root, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := instruction.CommitImport(root, plan); err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	_, stderr := captureOutput(t, func() error {
		return runCleanup([]string{"--root", rootPath, "--history-max-size", "1B", "--yes", "--json"})
	})
	if stderr != "" {
		t.Fatalf("cleanup stderr = %q", stderr)
	}
	root = reopenCLIImportRoot(t, rootPath)
	id := instruction.CanonicalImportID(bundle.Source.System, bundle.Records[0], "record", bundle.Records[0].CreatedAt)
	if _, err := instruction.Lookup(root, rootPath, id); err != nil {
		t.Fatalf("cleanup removed imported history: %v", err)
	}
}

func TestInstructionImportDigestAndOwnerGuardPrecedeRootRead(t *testing.T) {
	setOptionalEnv(t, envMe, "", false)
	clearInstructionAgentMarkers(t)
	bundle, _ := writeCLIImportBundle(t)
	missingRoot := filepath.Join(t.TempDir(), "missing")
	err := runInstruction([]string{"import", "--root", missingRoot, "--from", bundle, "--expect-sha256", strings.Repeat("0", 64), "--dry-run", "--json"})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("digest mismatch error = %v", err)
	}

	t.Setenv(envClaudeSession, "agent-owned")
	err = runInstruction([]string{"import", "--root", missingRoot, "--from", filepath.Join(t.TempDir(), "missing.json"), "--expect-sha256", strings.Repeat("0", 64), "--dry-run", "--json"})
	if err == nil || !strings.Contains(err.Error(), "outside an agent session") {
		t.Fatalf("agent-session error = %v", err)
	}
}

func reopenCLIImportRoot(t *testing.T, path string) *fsq.DeliveryRoot {
	t.Helper()
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(path, identity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func cliImportFileList(t *testing.T, root string) string {
	t.Helper()
	var files []string
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() {
			files = append(files, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return strings.Join(files, "\n")
}
