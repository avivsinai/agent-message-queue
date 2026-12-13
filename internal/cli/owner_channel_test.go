package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
)

func TestOwnerChannelBoardStatus(t *testing.T) {
	root := t.TempDir()
	digest, err := board.StoreDigestForBase(root)
	if err != nil {
		t.Fatal(err)
	}
	live := &board.ServeRecord{PID: os.Getpid(), StoreDigest: digest}
	stale := &board.ServeRecord{PID: 99999999, StoreDigest: digest}
	other := &board.ServeRecord{PID: os.Getpid(), StoreDigest: strings.Repeat("f", 64)}
	legacy := &board.ServeRecord{PID: os.Getpid()}
	for _, tc := range []struct {
		name   string
		record *board.ServeRecord
		own    *board.ServeRecord
		want   string
	}{
		{"served", live, nil, "served"},
		{"stale PID", stale, nil, "not served"},
		{"other store", other, nil, "not served (other store)"},
		{"matching per-process record", other, live, "served"},
		{"missing store digest", legacy, nil, "not served"},
		{"missing record", nil, nil, "not served"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(envGlobalRoot, filepath.Join(home, "global"))
			t.Setenv(envRoot, root)
			if tc.record != nil {
				if err := os.MkdirAll(filepath.Join(home, ".amq", "board"), 0o700); err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(tc.record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(home, ".amq", "board", "serve.json"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.own != nil {
				data, err := json.Marshal(tc.own)
				if err != nil {
					t.Fatal(err)
				}
				name := "serve." + strconv.Itoa(tc.own.PID) + ".json"
				if err := os.WriteFile(filepath.Join(home, ".amq", "board", name), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if got := ownerChannelBoardStatus(root); got != tc.want {
				t.Fatalf("board status = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOwnerChannelPhoneLive(t *testing.T) {
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	for _, tc := range []struct {
		name    string
		binding *binding.Binding
		want    bool
	}{
		{name: "live", binding: &binding.Binding{Name: "seat", Carrier: binding.CarrierMailbox, Root: root, Handle: "claude", Holder: holder}, want: true},
		{name: "stale", binding: &binding.Binding{Name: "seat", Carrier: binding.CarrierMailbox, Root: root, Handle: "claude", Holder: launch.HolderIdentity{PID: 99999999}}, want: false},
		{name: "other session", binding: &binding.Binding{Name: "seat", Carrier: binding.CarrierMailbox, Root: t.TempDir(), Handle: "claude", Holder: holder}, want: false},
		{name: "other handle", binding: &binding.Binding{Name: "seat", Carrier: binding.CarrierMailbox, Root: root, Handle: "codex", Holder: holder}, want: false},
		{name: "none", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(binding.EnvPath, filepath.Join(secureTempDirForTest(t), "remote", "binding.json"))
			t.Setenv(envGlobalRoot, filepath.Join(t.TempDir(), "global"))
			t.Setenv(envRoot, root)
			if tc.binding != nil {
				if err := binding.WriteNamed(*tc.binding); err != nil {
					t.Fatal(err)
				}
			}
			if got := ownerChannelPhoneLive(root, "claude"); got != tc.want {
				t.Fatalf("phone live = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestOwnerChannelDoctorOffered(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(envGlobalRoot, filepath.Join(home, "global"))
	root := filepath.Join(home, "mail")
	if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
		t.Fatal(err)
	}
	identity := []byte(`{"schema":1,"handle":"lead","harness":"claude","observed_at":"2026-12-13T00:00:00Z"}`)
	if err := os.WriteFile(filepath.Join(root, "agents", "lead", "identity.json"), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := captureStdout(t, func() error { return runCoopInstallHooks(nil) }); err != nil {
		t.Fatal(err)
	}
	checks := ownerChannelDoctorChecks(root, root)
	if len(checks) != 1 || checks[0].Name != "Claude owner channel" || checks[0].Status != "ok" || checks[0].Message != "post, wait, wake" {
		t.Fatalf("readiness = %+v", checks)
	}
}

func TestSendToUserReportsOwnerChannelAndDoctorReadiness(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(binding.EnvPath, filepath.Join(secureTempDirForTest(t), "remote", "binding.json"))
	t.Setenv(envGlobalRoot, filepath.Join(home, "global"))
	root := filepath.Join(home, "mail")
	if err := runInit([]string{"--root", root, "--agents", "lead,coder,user"}); err != nil {
		t.Fatal(err)
	}
	identity := []byte(`{"schema":1,"handle":"lead","harness":"claude","observed_at":"2026-12-13T00:00:00Z"}`)
	if err := os.WriteFile(filepath.Join(root, "agents", "lead", "identity.json"), identity, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "lead", "--to", "user", "--kind", "question", "--body", "Pick one", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		OwnerChannel *ownerChannelStatus `json:"owner_channel"`
	}
	if err := json.Unmarshal([]byte(raw), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.OwnerChannel == nil || sent.OwnerChannel.Board != "not served" || sent.OwnerChannel.Phone != "none" ||
		!strings.Contains(sent.OwnerChannel.Fix, "amq-board serve") || !strings.Contains(sent.OwnerChannel.Fix, "/amq-remote") {
		t.Fatalf("owner channel = %+v", sent.OwnerChannel)
	}

	raw, err = captureStdout(t, func() error {
		return runSend([]string{"--root", root, "--me", "lead", "--to", "coder", "--body", "Agent only", "--json"})
	})
	if err != nil {
		t.Fatal(err)
	}
	var agentSent map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &agentSent); err != nil {
		t.Fatal(err)
	}
	if _, found := agentSent["owner_channel"]; found {
		t.Fatalf("agent send gained owner channel: %s", raw)
	}

	raw, err = captureStdout(t, func() error { return runDoctor([]string{"--root", root, "--json"}) })
	if err != nil {
		t.Fatal(err)
	}
	var result doctorResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	var claudeRow, codexRow bool
	for _, check := range result.Checks {
		switch check.Name {
		case "Claude owner channel":
			claudeRow = true
			if check.Status != "warn" || !strings.Contains(check.Message, "not offered") || !strings.Contains(check.Message, "wait and wake") || !strings.Contains(check.Message, "amq coop install-hooks") {
				t.Fatalf("Claude readiness = %+v", check)
			}
		case "Codex owner channel":
			codexRow = true
		}
	}
	if !claudeRow || codexRow {
		t.Fatalf("readiness rows: Claude=%t Codex=%t", claudeRow, codexRow)
	}
}
