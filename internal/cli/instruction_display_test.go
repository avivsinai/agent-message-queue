package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const displayTestID = "2026-01-02T03-04-05.006Z_pid123_abcd1234"

var displayAlias = fmt.Sprintf("OR-%04d", 12)
var displaySecondAlias = fmt.Sprintf("OR-%04d", 13)
var displayThirdAlias = fmt.Sprintf("OR-%04d", 15)

func TestInstructionShowResolvesPaddedAndUnpaddedAlias(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	writeDisplaySidecar(t, root, `{"`+displayAlias+`":{"root":"base","id":"`+displayTestID+`"}}`)
	for _, value := range []string{"OR-12", displayAlias} {
		stdout, stderr, err := runDisplayInstruction(t, "show", value, "--root", root, "--json")
		if err != nil {
			t.Fatalf("show %s: %v, stderr = %q", value, err, stderr)
		}
		var out struct {
			AliasInput string             `json:"alias_input"`
			Record     instruction.Record `json:"record"`
		}
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatal(err)
		}
		if out.AliasInput != value || out.Record.MessageID != displayTestID || out.Record.DisplayNumber != displayAlias || out.Record.DisplayStatus != "ok" {
			t.Fatalf("show %s = %s", value, stdout)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "meta", "display-aliases.lock")); !os.IsNotExist(err) {
		t.Fatalf("show created alias lock: %v", err)
	}
}

func TestInstructionAliasNamesExactRootRerun(t *testing.T) {
	t.Run("session flag", func(t *testing.T) {
		base, _ := displayRoutingFixture(t)
		clearDisplayPins(t)
		t.Setenv(envRoot, base)
		requireDisplayAliasError(t, "without --session", "show", "OR-12", "--session", "work", "--json")
		requireDisplayAliasSuccess(t, "show", "OR-12", "--json")
		if err := fsq.EnsureRootDirs(filepath.Join(base, "other")); err != nil {
			t.Fatal(err)
		}
		requireDisplayAliasError(t, "--session work", "show", "OR-13", "--session", "other", "--json")
		requireDisplayAliasSuccess(t, "show", "OR-13", "--session", "work", "--json")
	})
	t.Run("explicit root", func(t *testing.T) {
		base, session := displayRoutingFixture(t)
		clearDisplayPins(t)
		requireDisplayAliasError(t, "--root "+base, "show", "OR-12", "--root", session, "--json")
		requireDisplayAliasSuccess(t, "show", "OR-12", "--root", base, "--json")
		requireDisplayAliasError(t, "--root "+session, "show", "OR-13", "--root", base, "--json")
		requireDisplayAliasSuccess(t, "show", "OR-13", "--root", session, "--json")
	})
	t.Run("root environment", func(t *testing.T) {
		base, session := displayRoutingFixture(t)
		clearDisplayPins(t)
		t.Setenv(envRoot, session)
		requireDisplayAliasError(t, "--root "+base, "show", "OR-12", "--json")
		requireDisplayAliasSuccess(t, "show", "OR-12", "--root", base, "--json")
		clearDisplayPins(t)
		t.Setenv(envRoot, base)
		requireDisplayAliasError(t, "--root "+session, "show", "OR-13", "--json")
		requireDisplayAliasSuccess(t, "show", "OR-13", "--root", session, "--json")
	})
	t.Run("managed pin", func(t *testing.T) {
		base, session := displayRoutingFixture(t)
		setDisplayPins(t, base, session, "work")
		requireDisplayAliasError(t, "without --session", "show", "OR-12", "--json")
		setDisplayPins(t, base, base, "")
		requireDisplayAliasSuccess(t, "show", "OR-12", "--json")
		requireDisplayAliasError(t, "--session work", "show", "OR-13", "--json")
		requireDisplayAliasSuccess(t, "show", "OR-13", "--session", "work", "--json")
	})
}

func displayRoutingFixture(t *testing.T) (base, session string) {
	t.Helper()
	base = writeDisplayFixture(t, "base", displayTestID)
	session = filepath.Join(base, "work")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(session, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(fsq.AgentOutboxSent(base, thread.HumanHandle), displayTestID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(session, thread.HumanHandle), displayTestID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	writeDisplaySidecar(t, base, `{"`+displayAlias+`":{"root":"base","id":"`+displayTestID+`"},"`+displaySecondAlias+`":{"root":"session/work","id":"`+displayTestID+`"}}`)
	return base, session
}

func TestInstructionCanonicalCopyDoesNotInheritAlias(t *testing.T) {
	base := writeDisplayFixture(t, "base", displayTestID)
	session := filepath.Join(base, "work")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(session, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(fsq.AgentOutboxSent(base, thread.HumanHandle), displayTestID+".md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(session, thread.HumanHandle), displayTestID+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	writeDisplaySidecar(t, base, `{"`+displayAlias+`":{"root":"base","id":"`+displayTestID+`"}}`)
	setDisplayPins(t, base, session, "work")
	stdout, stderr, err := runDisplayInstruction(t, "show", displayTestID, "--json")
	if err != nil {
		t.Fatalf("canonical show: %v, stderr = %q", err, stderr)
	}
	var out struct {
		Record instruction.Record `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Record.DisplayNumber != "" || out.Record.DisplayStatus != "unavailable" || out.Record.DisplayReason != "not_allocated" {
		t.Fatalf("canonical copy = %s", stdout)
	}
}

func TestInstructionWritesRefuseAliasInput(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayAlias)
	setOptionalEnv(t, envMe, "", false)
	_, _, err := runDisplayInstruction(t, "promote", displayAlias, "--root", root, "--me", "user", "--json")
	if GetExitCode(err) != ExitUsage || !strings.Contains(err.Error(), "aliases are display-only") {
		t.Fatalf("promote alias error = %v", err)
	}
	_, _, err = runDisplayInstruction(t, "show", "N01", "--root", root, "--json")
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("malformed alias error = %v", err)
	}
}

func TestInstructionResolveRefusesWhitespaceIDsWithoutWrite(t *testing.T) {
	for _, tc := range []struct{ name, id string }{
		{name: "alias", id: " OR-12"},
		{name: "canonical leading space", id: " capture"},
		{name: "canonical trailing space", id: "capture "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := writeDisplayFixture(t, "base", tc.id)
			path := filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), tc.id+".md")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = runDisplayInstruction(t, "resolve", tc.id, "--state", "done", "--expected", "current", "--root", root, "--me", "user", "--json")
			if GetExitCode(err) != ExitUsage {
				t.Fatalf("whitespace ID error = %v", err)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != string(before) {
				t.Fatalf("planted file changed: %v", err)
			}
		})
	}
}

func TestInstructionCanonicalShowReportsMissingDisplayState(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	stdout, stderr, err := runDisplayInstruction(t, "show", displayTestID, "--root", root, "--json")
	if err != nil {
		t.Fatalf("show: %v, stderr = %q", err, stderr)
	}
	var out struct {
		Record instruction.Record `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Record.DisplayStatus != "unavailable" || out.Record.DisplayReason != "not_initialized" {
		t.Fatalf("show = %s", stdout)
	}
}

func TestInstructionPromotedCaptureKeepsOwnerDisplayKind(t *testing.T) {
	root := t.TempDir()
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	input := writeInstructionCLICapture(t, root, "standing-capture", "Use the standing order.\n", time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	_, _, err := runDisplayInstruction(t, "promote", input.EventID, "--kind", "standing-order", "--root", root, "--me", "user", "--json")
	if err != nil {
		t.Fatal(err)
	}
	writeDisplaySidecar(t, root, `{"`+displayAlias+`":{"root":"base","id":"`+input.EventID+`"}}`)
	stdout, _, err := runDisplayInstruction(t, "list", "--root", root, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list []instruction.Projection
	if err := json.Unmarshal([]byte(stdout), &list); err != nil || len(list) != 1 {
		t.Fatalf("list = %s, %v", stdout, err)
	}
	if list[0].Record.DisplayNumber != displayAlias || list[0].Record.DisplayStatus != "ok" {
		t.Fatalf("list display = %s", stdout)
	}
	for _, id := range []string{input.EventID, "OR-12"} {
		stdout, _, err = runDisplayInstruction(t, "show", id, "--root", root, "--json")
		if err != nil {
			t.Fatal(err)
		}
		var show struct {
			Record instruction.Record `json:"record"`
		}
		if err := json.Unmarshal([]byte(stdout), &show); err != nil {
			t.Fatal(err)
		}
		if show.Record.DisplayNumber != displayAlias || show.Record.DisplayStatus != "ok" {
			t.Fatalf("show %s display = %s", id, stdout)
		}
	}
}

func TestInstructionIgnoresSessionLocalSidecar(t *testing.T) {
	base := writeDisplayFixture(t, "base", displayTestID)
	session := filepath.Join(base, "work")
	if err := fsq.EnsureRootDirs(session); err != nil {
		t.Fatal(err)
	}
	writeDisplaySidecar(t, session, `{"`+displayThirdAlias+`":{"root":"session/work","id":"`+displayTestID+`"}}`)
	setDisplayPins(t, base, session, "work")
	_, _, err := runDisplayInstruction(t, "show", "OR-15", "--json")
	if GetExitCode(err) != ExitActionRequired || !strings.Contains(err.Error(), "not_initialized") {
		t.Fatalf("session sidecar error = %v", err)
	}
}

func TestInstructionReadsCreateNoDisplayState(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	before, err := os.ReadDir(filepath.Join(root, "meta"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := runDisplayInstruction(t, "show", displayTestID, "--root", root, "--json"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runDisplayInstruction(t, "list", "--root", root, "--json"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadDir(filepath.Join(root, "meta"))
	if err != nil || len(after) != len(before) {
		t.Fatalf("metadata entries changed: before %v, after %v, err %v", before, after, err)
	}
	for i := range before {
		if before[i].Name() != after[i].Name() {
			t.Fatalf("metadata entry added: %q", after[i].Name())
		}
	}
}

func TestInstructionListDisplaysMatchingAlias(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	writeDisplaySidecar(t, root, `{"`+displayAlias+`":{"root":"base","id":"`+displayTestID+`"}}`)
	stdout, stderr, err := runDisplayInstruction(t, "list", "--root", root, "--json")
	if err != nil {
		t.Fatalf("list: %v, stderr = %q", err, stderr)
	}
	var out []instruction.Projection
	if err := json.Unmarshal([]byte(stdout), &out); err != nil || len(out) != 1 {
		t.Fatalf("list = %s, %v", stdout, err)
	}
	if out[0].Record.DisplayNumber != displayAlias || out[0].Record.DisplayStatus != "ok" {
		t.Fatalf("list = %s", stdout)
	}
}

func TestInstructionAliasFailureKeepsCanonicalLookup(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	writeDisplaySidecar(t, root, `{"OR-12":{"root":"base","id":"`+displayTestID+`"},"`+displayAlias+`":{"root":"base","id":"other"}}`)
	_, _, err := runDisplayInstruction(t, "show", "OR-12", "--root", root, "--json")
	if GetExitCode(err) != ExitActionRequired {
		t.Fatalf("colliding alias error = %v", err)
	}
	stdout, stderr, err := runDisplayInstruction(t, "show", displayTestID, "--root", root, "--json")
	if err != nil {
		t.Fatalf("canonical show: %v, stderr = %q", err, stderr)
	}
	var out struct {
		Record instruction.Record `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Record.DisplayStatus != "unavailable" || out.Record.DisplayReason != "duplicate_number" {
		t.Fatalf("canonical show = %s", stdout)
	}
}

func TestInstructionShowRefusesAliasForDifferentRecordKind(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	writeDisplaySidecarAliases(t, root, `{"owner_record":{},"question":{},"standing_order":{"S3":{"root":"base","id":"`+displayTestID+`"}}}`)
	_, _, err := runDisplayInstruction(t, "show", "S3", "--root", root, "--json")
	if GetExitCode(err) != ExitNotFound || !strings.Contains(err.Error(), "wrong_kind") {
		t.Fatalf("wrong-kind alias error = %v", err)
	}
}

func TestInstructionUnknownAliasIsNotFound(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	writeDisplaySidecar(t, root, `{}`)
	_, _, err := runDisplayInstruction(t, "show", "OR-12", "--root", root, "--json")
	if GetExitCode(err) != ExitNotFound {
		t.Fatalf("unknown alias error = %v", err)
	}
}

func writeDisplayFixture(t *testing.T, session, id string) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), ".agent-mail")
	root := base
	if session != "base" {
		root = filepath.Join(base, session)
	}
	if err := fsq.EnsureRootDirs(root); err != nil {
		t.Fatal(err)
	}
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id,
		From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: "owner-instructions",
		Kind: format.KindTodo, Created: "2026-01-02T03:04:05.006Z"}, Body: "Use the safe option.\n"}
	data, err := msg.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), id+".md"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

func writeDisplaySidecar(t *testing.T, base, ownerAliases string) {
	t.Helper()
	writeDisplaySidecarAliases(t, base, `{"owner_record":`+ownerAliases+`,"question":{},"standing_order":{}}`)
}

func writeDisplaySidecarAliases(t *testing.T, base, aliases string) {
	t.Helper()
	data := `{"schema":1,"import_pending":false,"next":{"owner_record":14,"question":13,"standing_order":4},"aliases":` + aliases + `}`
	if err := os.WriteFile(filepath.Join(base, "meta", "display-aliases.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func clearDisplayPins(t *testing.T) {
	t.Helper()
	for _, name := range []string{envRoot, envBaseRoot, envRootID, envBaseRootID, envSession} {
		setOptionalEnv(t, name, "", false)
	}
}

func requireDisplayAliasError(t *testing.T, want string, args ...string) {
	t.Helper()
	_, _, err := runDisplayInstruction(t, args...)
	if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), want) {
		t.Fatalf("alias error = %v, want %q", err, want)
	}
}

func requireDisplayAliasSuccess(t *testing.T, args ...string) {
	t.Helper()
	_, stderr, err := runDisplayInstruction(t, args...)
	if err != nil {
		t.Fatalf("alias rerun: %v, stderr = %q", err, stderr)
	}
}

func setDisplayPins(t *testing.T, base, session, name string) {
	t.Helper()
	rootID, baseID := treeIdentityTokens(session, base)
	t.Setenv(envRoot, session)
	t.Setenv(envBaseRoot, base)
	t.Setenv(envRootID, rootID)
	t.Setenv(envBaseRootID, baseID)
	t.Setenv(envSession, name)
	setOptionalEnv(t, envMe, "", false)
}

func runDisplayInstruction(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	setOptionalEnv(t, envMe, "", false)
	stdout, stderr = captureOutput(t, func() error {
		err = runInstruction(args)
		return nil
	})
	return stdout, stderr, err
}
