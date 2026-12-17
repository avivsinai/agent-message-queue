package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/instruction"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const displayTestID = "2026-01-02T03-04-05.006Z_pid123_abcd1234"
const displayAlias = "OR-" + "0012"
const displaySecondAlias = "OR-" + "0013"

func TestInstructionShowResolvesPaddedAndUnpaddedAlias(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	writeDisplaySidecar(t, root, `{"`+displayAlias+`":{"root":"base","id":"`+displayTestID+`"}}`)
	for _, value := range []string{"OR-12", displayAlias} {
		stdout, stderr, err := runDisplayInstruction(t, "show", value, "--root", root, "--json")
		if err != nil {
			t.Fatalf("show %s: %v, stderr = %q", value, err, stderr)
		}
		var out struct {
			AliasInput   string             `json:"alias_input"`
			Record       instruction.Record `json:"record"`
			DisplayState string             `json:"display_status"`
		}
		if err := json.Unmarshal([]byte(stdout), &out); err != nil {
			t.Fatal(err)
		}
		if out.AliasInput != value || out.Record.MessageID != displayTestID || out.Record.DisplayNumber != displayAlias || out.DisplayState != "ok" {
			t.Fatalf("show %s = %s", value, stdout)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "meta", "display-aliases.lock")); !os.IsNotExist(err) {
		t.Fatalf("show created alias lock: %v", err)
	}
}

func TestInstructionAliasNamesExactRootRerun(t *testing.T) {
	base := t.TempDir()
	session := filepath.Join(base, "work")
	for _, root := range []string{base, session} {
		if err := fsq.EnsureRootDirs(root); err != nil {
			t.Fatal(err)
		}
		if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
			t.Fatal(err)
		}
	}
	writeDisplaySidecar(t, base, `{"`+displayAlias+`":{"root":"base","id":"`+displayTestID+`"},"`+displaySecondAlias+`":{"root":"session/work","id":"`+displayTestID+`"}}`)
	setDisplayPins(t, base, session, "work")
	_, _, err := runDisplayInstruction(t, "show", "OR-12", "--json")
	if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "without --session") {
		t.Fatalf("base target from session: %v", err)
	}
	t.Setenv(envRoot, base)
	t.Setenv(envRootID, os.Getenv(envBaseRootID))
	t.Setenv(envSession, "")
	_, _, err = runDisplayInstruction(t, "show", "OR-13", "--json")
	if GetExitCode(err) != ExitContextMismatch || !strings.Contains(err.Error(), "--session work") {
		t.Fatalf("session target from base: %v", err)
	}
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
		Record       instruction.Record `json:"record"`
		DisplayState string             `json:"display_status"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.Record.DisplayNumber != "" || out.DisplayState != "unavailable" || out.Record.DisplayReason != "not_allocated" {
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
	_, _, err = runDisplayInstruction(t, "show", "N0142", "--root", root, "--json")
	if GetExitCode(err) != ExitUsage {
		t.Fatalf("malformed alias error = %v", err)
	}
}

func TestInstructionCanonicalShowReportsMissingDisplayState(t *testing.T) {
	root := writeDisplayFixture(t, "base", displayTestID)
	stdout, stderr, err := runDisplayInstruction(t, "show", displayTestID, "--root", root, "--json")
	if err != nil {
		t.Fatalf("show: %v, stderr = %q", err, stderr)
	}
	var out struct {
		Record       instruction.Record `json:"record"`
		DisplayState string             `json:"display_status"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.DisplayState != "unavailable" || out.Record.DisplayReason != "not_initialized" {
		t.Fatalf("show = %s", stdout)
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
		Record       instruction.Record `json:"record"`
		DisplayState string             `json:"display_status"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatal(err)
	}
	if out.DisplayState != "unavailable" || out.Record.DisplayReason != "duplicate_number" {
		t.Fatalf("canonical show = %s", stdout)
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
	base := t.TempDir()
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
	data := `{"schema":1,"import_pending":false,"next":{"owner_record":14,"question":13,"standing_order":1},"aliases":{"owner_record":` + ownerAliases + `,"question":{},"standing_order":{}}}`
	if err := os.WriteFile(filepath.Join(base, "meta", "display-aliases.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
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
