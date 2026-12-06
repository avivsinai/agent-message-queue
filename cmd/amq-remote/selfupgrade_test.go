package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

func TestPageServerBusyIncludesUnreadCompletedOutcome(t *testing.T) {
	srv := &pageServer{pages: map[string]*localPage{}}
	page := registerPage("http://localhost", "test", []byte("challenge"), func(pageResult) (string, error) { return "yes", nil })
	st := srv.add(page)
	if _, reason := srv.Busy(); !strings.Contains(reason, "page") {
		t.Fatalf("live page: %q", reason)
	}
	page.once.Do(func() {
		page.message, _ = page.finish(pageResult{})
		page.ok = true
		close(page.done)
	})
	if _, reason := srv.Busy(); !strings.Contains(reason, "outcome") {
		t.Fatalf("unread result: %q", reason)
	}
	outcome, err := srv.wait(st.Token, time.Second)
	if err != nil || !outcome.OK || !outcome.Done {
		t.Fatalf("wait: %+v, %v", outcome, err)
	}
	if busy, _ := srv.Busy(); busy {
		t.Fatal("consumed outcome remains busy")
	}
}

type remoteRefreshControllerStub struct {
	status  selfupgrade.Status
	settles atomic.Int32
}

func (s *remoteRefreshControllerStub) Check(time.Time) selfupgrade.Decision {
	return selfupgrade.Decision{}
}
func (s *remoteRefreshControllerStub) Arm(selfupgrade.ImageEvidence, time.Time) error { return nil }
func (s *remoteRefreshControllerStub) Replace(time.Time, []string, []string) error {
	return selfupgrade.ErrNoArmedAttempt
}
func (s *remoteRefreshControllerStub) Settle(time.Time) error     { s.settles.Add(1); return nil }
func (s *remoteRefreshControllerStub) Status() selfupgrade.Status { return s.status }
func (s *remoteRefreshControllerStub) SetWaitingOn(string)        {}

func TestServeSettlesOnceAfterCleanRegularTick(t *testing.T) {
	controller := &remoteRefreshControllerStub{}
	refresh := newRemoteRefresh(controller, nil)
	settled := false
	refresh.settleAfterCleanTick(false, &settled)
	if settled || controller.settles.Load() != 0 {
		t.Fatal("dirty tick settled")
	}
	for range []int{1, 2} {
		refresh.settleAfterCleanTick(true, &settled)
	}
	if controller.settles.Load() != 1 {
		t.Fatalf("settles = %d, want one", controller.settles.Load())
	}
}

func TestUpOnlyArmedHandoffSkipsCrashBudget(t *testing.T) {
	r := newRemoteRefresh(&remoteRefreshControllerStub{}, nil)
	err := r.replaceUp()
	if !errors.Is(err, selfupgrade.ErrNoArmedAttempt) {
		t.Fatalf("unarmed exit classified as replacement failure: %v", err)
	}
}

func TestIPCOneLineRefreshStatusIsAObservation(t *testing.T) {
	root, err := os.MkdirTemp("/Users/aviv.s/workspace/agent-message-queue-wt-scratch/amit8/rcew", "ipc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	server, err := ipc.Listen(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(ctx) }()
	defer func() { cancel(); <-done }()
	controller := &remoteRefreshControllerStub{status: selfupgrade.Status{State: selfupgrade.StateNone}}
	refresh := newRemoteRefresh(controller, nil)
	refresh.refreshStatus()
	server.SetSelfUpgrade(refresh.ipcStatus)
	observed, _, err := ipc.EndpointFeatures(root)
	if err != nil || observed.SelfUpgrade == nil || observed.SelfUpgrade.State != selfupgrade.StateNone {
		t.Fatalf("observation = %+v, %v", observed, err)
	}
	controller.status.State = selfupgrade.StateHeld
	if observed.SelfUpgrade.State != selfupgrade.StateNone {
		t.Fatal("IPC result aliases the live Controller status")
	}
}

func TestDefaultUpSelfAndChildImageSeparateStableAndRunningLocators(t *testing.T) {
	stable := "/stable/amq-remote"
	t.Setenv(selfupgrade.EnvInstalledImage, stable)
	if got := defaultUpSelf(); got != stable {
		t.Fatalf("default --self = %q", got)
	}
	spawner, ok := newExecSpawner(stable).(*execSpawner)
	if !ok || spawner.binary != executablePath() {
		t.Fatalf("child must use the up's verified running image: %#v", spawner)
	}
	found := map[string]string{}
	for _, entry := range spawner.env {
		key, value, _ := strings.Cut(entry, "=")
		found[key] = value
	}
	if found[selfupgrade.EnvInstalledImage] != stable || found[envRemoteSupervised] != "1" {
		t.Fatalf("stable=%q supervised=%q", found[selfupgrade.EnvInstalledImage], found[envRemoteSupervised])
	}
}

func TestStableSupervisedEnvironmentExplicitlyBuildsRequiredVariables(t *testing.T) {
	t.Setenv("UNRELATED_REMOTE_TEST_VALUE", "kept")
	t.Setenv(envRemoteSupervised, "")
	t.Setenv(selfupgrade.EnvInstalledImage, "untrusted")
	got := supervisedRemoteEnv(os.Environ(), "/stored/amq-remote")
	found := map[string]string{}
	wantLocator := "/stored/amq-remote"
	for _, entry := range got {
		key, value, _ := strings.Cut(entry, "=")
		found[key] = value
	}
	if found[envRemoteSupervised] != "1" || found[selfupgrade.EnvInstalledImage] != wantLocator || found["UNRELATED_REMOTE_TEST_VALUE"] != "kept" {
		t.Fatalf("supervised=%q installed=%q want installed=%q unrelated=%q", found[envRemoteSupervised], found[selfupgrade.EnvInstalledImage], wantLocator, found["UNRELATED_REMOTE_TEST_VALUE"])
	}
}
