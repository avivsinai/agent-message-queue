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

func TestInstructionNativeStandingOrderUsesStandingAlias(t *testing.T) {
	root := writeDisplayFixtureKind(t, "base", displayTestID, format.KindDecision, []string{"standing-order"})
	writeDisplaySidecarAliases(t, root, `{"standing_order":{"S3":{"root":"base","id":"`+displayTestID+`"}}}`)
	stdout, _, err := runDisplayInstruction(t, "show", "S3", "--root", root, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var show struct {
		Record instruction.Record `json:"record"`
	}
	if err := json.Unmarshal([]byte(stdout), &show); err != nil {
		t.Fatal(err)
	}
	if show.Record.DisplayNumber != "S3" || show.Record.DisplayStatus != "ok" {
		t.Fatalf("show = %s", stdout)
	}
	stdout, _, err = runDisplayInstruction(t, "list", "--root", root, "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list []instruction.Projection
	if err := json.Unmarshal([]byte(stdout), &list); err != nil || len(list) != 1 {
		t.Fatalf("list = %s, %v", stdout, err)
	}
	if list[0].Record.DisplayNumber != "S3" || list[0].Record.DisplayStatus != "ok" {
		t.Fatalf("list = %s", stdout)
	}
}

func TestInstructionAliasFailures(t *testing.T) {
	emptyAliases := `{"owner_record":{},"standing_order":{}}`
	tests := []struct {
		name            string
		id              string
		aliases         string
		args            []string
		wantExit        int
		wantReason      string
		sessionSidecar  bool
		unchanged       bool
		canonicalReason string
		listReason      string
	}{
		{name: "write refuses alias", id: displayAlias, aliases: emptyAliases, args: []string{"promote", displayAlias, "--me", "user"}, wantExit: ExitUsage, wantReason: "aliases are display-only", unchanged: true},
		{name: "malformed alias", aliases: emptyAliases, args: []string{"show", "N01"}, wantExit: ExitUsage, wantReason: "invalid_alias"},
		{name: "unknown alias", aliases: emptyAliases, args: []string{"show", "OR-12"}, wantExit: ExitNotFound, wantReason: "unknown_alias"},
		{name: "wrong kind", aliases: `{"standing_order":{"S3":{"root":"base","id":"` + displayTestID + `"}}}`, args: []string{"show", "S3"}, wantExit: ExitNotFound, wantReason: "wrong_kind", listReason: "not_allocated"},
		{name: "collision", aliases: `{"owner_record":{"OR-12":{"root":"base","id":"` + displayTestID + `"},"` + displayAlias + `":{"root":"base","id":"other"}}}`, args: []string{"show", "OR-12"}, wantExit: ExitActionRequired, wantReason: "duplicate_number", canonicalReason: "duplicate_number"},
		{name: "session sidecar is not base state", aliases: `{"owner_record":{"` + displayThirdAlias + `":{"root":"session/work","id":"` + displayTestID + `"}}}`, args: []string{"show", "OR-15"}, wantExit: ExitActionRequired, wantReason: "not_initialized", sessionSidecar: true},
		{name: "canonical show reports missing state", args: []string{"show", displayTestID}, wantReason: "not_initialized"},
		{name: "alias whitespace", id: " OR-12", args: []string{"resolve", " OR-12", "--state", "done", "--expected", "current", "--me", "user"}, wantExit: ExitUsage, wantReason: "whitespace", unchanged: true},
		{name: "canonical leading whitespace", id: " capture", args: []string{"resolve", " capture", "--state", "done", "--expected", "current", "--me", "user"}, wantExit: ExitUsage, wantReason: "whitespace", unchanged: true},
		{name: "canonical trailing whitespace", id: "capture ", args: []string{"resolve", "capture ", "--state", "done", "--expected", "current", "--me", "user"}, wantExit: ExitUsage, wantReason: "whitespace", unchanged: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			id := tc.id
			if id == "" {
				id = displayTestID
			}
			root := writeDisplayFixture(t, "base", id)
			args := append([]string{}, tc.args...)
			if tc.sessionSidecar {
				session := filepath.Join(root, "work")
				if err := fsq.EnsureRootDirs(session); err != nil {
					t.Fatal(err)
				}
				writeDisplaySidecarAliases(t, session, tc.aliases)
				setDisplayPins(t, root, session, "work")
			} else {
				if tc.aliases != "" {
					writeDisplaySidecarAliases(t, root, tc.aliases)
				}
				args = append(args, "--root", root)
			}
			args = append(args, "--json")
			path := filepath.Join(fsq.AgentOutboxSent(root, thread.HumanHandle), id+".md")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stdout, _, err := runDisplayInstruction(t, args...)
			if tc.wantExit == 0 {
				if err != nil {
					t.Fatal(err)
				}
			} else if GetExitCode(err) != tc.wantExit || !strings.Contains(err.Error(), tc.wantReason) {
				t.Fatalf("error = %v, want exit %d and %q", err, tc.wantExit, tc.wantReason)
			}
			if tc.wantReason != "" && tc.wantExit == 0 {
				var out struct {
					Record instruction.Record `json:"record"`
				}
				if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Record.DisplayStatus != "unavailable" || out.Record.DisplayReason != tc.wantReason {
					t.Fatalf("show = %s, %v", stdout, err)
				}
			}
			if tc.unchanged {
				after, err := os.ReadFile(path)
				if err != nil || string(after) != string(before) {
					t.Fatalf("planted file changed: %v", err)
				}
			}
			if tc.canonicalReason != "" {
				stdout, _, err := runDisplayInstruction(t, "show", displayTestID, "--root", root, "--json")
				if err != nil {
					t.Fatal(err)
				}
				var out struct {
					Record instruction.Record `json:"record"`
				}
				if err := json.Unmarshal([]byte(stdout), &out); err != nil || out.Record.DisplayStatus != "unavailable" || out.Record.DisplayReason != tc.canonicalReason {
					t.Fatalf("canonical show = %s, %v", stdout, err)
				}
			}
			if tc.listReason != "" {
				stdout, _, err := runDisplayInstruction(t, "list", "--root", root, "--json")
				if err != nil {
					t.Fatal(err)
				}
				var list []instruction.Projection
				if err := json.Unmarshal([]byte(stdout), &list); err != nil || len(list) != 1 || list[0].Record.DisplayReason != tc.listReason {
					t.Fatalf("list = %s, %v", stdout, err)
				}
			}
		})
	}
}

func writeDisplayFixture(t *testing.T, session, id string) string {
	t.Helper()
	return writeDisplayFixtureKind(t, session, id, format.KindTodo, nil)
}

func writeDisplayFixtureKind(t *testing.T, session, id, kind string, labels []string) string {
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
		Kind: kind, Labels: labels, Created: "2026-01-02T03:04:05.006Z"}, Body: "Use the safe option.\n"}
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
	writeDisplaySidecarAliases(t, base, `{"owner_record":`+ownerAliases+`,"standing_order":{}}`)
}

func writeDisplaySidecarAliases(t *testing.T, base, aliases string) {
	t.Helper()
	data := `{"schema":1,"aliases":` + aliases + `}`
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
