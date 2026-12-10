package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func TestTeamCreateRejectsWrongProjectRootBeforeReservation(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	cfg, _ := loadConfig(f.env.Dir)
	repository, _ := teamRepository(cfg.Board.TeamRoots, request.Repository)
	declared, err := json.Marshal(map[string]string{"root": f.base})
	if err != nil {
		t.Fatal(err)
	}
	amqrc := filepath.Join(repository.ProjectRoot, ".amqrc")
	if err := os.WriteFile(amqrc, declared, 0o600); err != nil {
		t.Fatal(err)
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason != errTeamProjectRootConflict.Error() {
		t.Fatalf("wrong project root refusal = %+v", result)
	}
	if strings.Contains(result.Reason, repository.ProjectRoot) || strings.Contains(result.Reason, "/") {
		t.Fatalf("wrong project root refusal leaked a command path: %q", result.Reason)
	}
	if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("refused action was reserved: found=%t, error=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name)); !os.IsNotExist(err) {
		t.Fatalf("refused preflight created a session: %v", err)
	}
	after, err := os.ReadFile(amqrc)
	if err != nil || string(after) != string(declared) {
		t.Fatalf("project root declaration changed: %s, error=%v", after, err)
	}
}

func TestTeamCreateRejectsUnavailableLauncherBeforeReservation(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	runner := f.env.Run.(execRunner)
	for index, entry := range runner.amqEnv {
		if strings.HasPrefix(entry, "PATH=") {
			runner.amqEnv[index] = "PATH=" + t.TempDir()
		}
	}
	f.env.Run = runner
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || result.Reason == "" || (!strings.Contains(result.Reason, "managed launcher") && !strings.Contains(result.Reason, "tmux")) {
		t.Fatalf("unavailable launcher refusal = %+v", result)
	}
	if _, found, err := f.store.LookupOwnerAction(q); err != nil || found {
		t.Fatalf("refused launcher action was reserved: found=%t, error=%v", found, err)
	}
	if _, err := os.Stat(filepath.Join(f.base, request.Name)); !os.IsNotExist(err) {
		t.Fatalf("unavailable-launcher preflight created a session: %v", err)
	}
}

func TestTeamCreateRefusesMissingRealChildLeadBeforeMission(t *testing.T) {
	f, q, request, operations := realTeamRecoveryFixture(t)
	realApply := operations.apply
	calls := 0
	operations.apply = func(ctx context.Context, applyRequest launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error) {
		applied, err := realApply(ctx, applyRequest)
		if err != nil {
			return applied, err
		}
		child := filepath.Join(f.base, request.Name)
		cfg, err := config.LoadConfig(filepath.Join(child, "meta", "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Agents = []string{"user"}
		identity, err := fsq.SnapshotDeliveryRoot(child)
		if err != nil {
			t.Fatal(err)
		}
		root, err := fsq.OpenDeliveryRoot(child, identity)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = root.Close() }()
		if err := config.WriteConfigOn(root, cfg, true); err != nil {
			t.Fatal(err)
		}
		return applied, nil
	}
	operations.exec = func(ctx context.Context, env board.Env, dir string, argv []string, stdin io.Reader) ([]byte, error) {
		calls++
		return execPinnedOwnerAMQ(ctx, env, dir, argv, stdin)
	}
	result := submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	if result.Indeterminate || !strings.Contains(result.Reason, "team lead is absent from the real child roster") || calls != 0 {
		t.Fatalf("missing child lead result = %+v, Mission calls=%d", result, calls)
	}
}

func TestTeamCreateSavesSessionMutationBeforeCallingCLI(t *testing.T) {
	f, q, _, operations := realTeamRecoveryFixture(t)
	calls := 0
	operations.afterSessionCreate = func() {
		calls++
		panic("injected interruption after real session creation")
	}
	func() {
		defer func() {
			if got := recover(); got != "injected interruption after real session creation" {
				t.Fatalf("session interruption = %v", got)
			}
		}()
		_ = submitTeamCreate(t.Context(), f.store, f.env, f.state, q, operations, func(context.Context) bool { return true })
	}()
	if calls != 1 {
		t.Fatalf("session interruption calls = %d", calls)
	}
	saved, found, err := f.store.LookupOwnerAction(q)
	if err != nil || !found || saved.State != teamSessionCreating || saved.Terminal {
		t.Fatalf("session mutation was not saved before the CLI boundary: %+v, found=%t, error=%v", saved, found, err)
	}
}
