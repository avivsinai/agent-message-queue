package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type bridgeTestController struct {
	decision   selfupgrade.Decision
	checks     int
	arms       int
	replaces   int
	settles    int
	settleErr  []error
	argv       []string
	replaceErr error
	onCheck    func()
}

func (f *bridgeTestController) Check(time.Time) selfupgrade.Decision {
	f.checks++
	if f.onCheck != nil {
		f.onCheck()
	}
	return f.decision
}
func (f *bridgeTestController) Arm(selfupgrade.ImageEvidence, time.Time) error {
	f.arms++
	return nil
}
func (f *bridgeTestController) Replace(_ time.Time, argv, _ []string) error {
	f.replaces++
	f.argv = append([]string(nil), argv...)
	return f.replaceErr
}
func (f *bridgeTestController) Settle(time.Time) error {
	f.settles++
	if len(f.settleErr) != 0 {
		err := f.settleErr[0]
		f.settleErr = f.settleErr[1:]
		return err
	}
	return nil
}

type bridgeTestRefresher struct {
	settles      int
	arms         int
	events       *[]string
	onSecondPass func()
	onReplace    func()
	onSecondArm  func()
	replaced     bool
}

func (f *bridgeTestRefresher) settle() error {
	f.settles++
	*f.events = append(*f.events, "settle")
	if f.settles == 2 && f.onSecondPass != nil {
		f.onSecondPass()
	}
	return nil
}
func (f *bridgeTestRefresher) processKey() string { return "" }

func (f *bridgeTestRefresher) armReady() (func(), error) {
	f.arms++
	*f.events = append(*f.events, "arm")
	if f.replaced {
		if f.arms == 2 && f.onSecondArm != nil {
			f.onSecondArm()
		}
		return nil, nil
	}
	return func() {
		*f.events = append(*f.events, "replace")
		f.replaced = true
		if f.onReplace != nil {
			f.onReplace()
		}
	}, nil
}

func TestSwarmConfiguredSwitchReachesRealController(t *testing.T) {
	t.Setenv(selfupgrade.EnvNoSelfUpgrade, "")
	driver := newBridgeRefresher(BridgeConfig{Version: "1.0.0", NoSelfUpgrade: true, StateDir: t.TempDir()})
	refresh, ok := driver.(*bridgeRefreshDriver)
	if !ok {
		t.Fatalf("refresher = %T, want Production Controller driver", driver)
	}
	ctrl, ok := refresh.ctrl.(*selfupgrade.Controller)
	if !ok {
		t.Fatalf("controller = %T; want real Controller", refresh.ctrl)
	}
	status := ctrl.Status()
	if status.Enabled || status.DisabledReason != "--no-self-upgrade" || status.State != selfupgrade.StateDisabled {
		t.Fatalf("status = %+v, want config's flag veto", status)
	}
}

func TestSwarmDisabledDecisionNeverArmsOrReplaces(t *testing.T) {
	ctrl := &bridgeTestController{decision: selfupgrade.Decision{State: selfupgrade.StateDisabled}}
	driver := &bridgeRefreshDriver{ctrl: ctrl, now: time.Now}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	replace, err := driver.armReady()
	if err != nil || replace != nil || ctrl.arms != 0 || ctrl.replaces != 0 {
		t.Fatalf("disabled decision = %v armed=%d replaced=%d error=%v", replace != nil, ctrl.arms, ctrl.replaces, err)
	}
}

func TestSwarmRefreshRetriesSettleBeforeCheckOrArm(t *testing.T) {
	ctrl := &bridgeTestController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, settleErr: []error{errors.New("record failed")}}
	driver := &bridgeRefreshDriver{ctrl: ctrl, now: time.Now}
	if err := driver.settle(); err == nil {
		t.Fatal("first settle succeeded; want retryable refusal")
	}
	replace, err := driver.armReady()
	if err != nil || replace != nil || ctrl.checks != 0 || ctrl.arms != 0 {
		t.Fatalf("unsettled driver checked or armed: %v, %v", replace != nil, err)
	}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	if ctrl.settles != 2 {
		t.Fatalf("settles = %d, want first failure and one successful retry", ctrl.settles)
	}
	replace, err = driver.armReady()
	if err != nil || replace == nil || ctrl.checks != 1 || ctrl.arms != 1 {
		t.Fatalf("settled READY driver = %v, %v", replace != nil, err)
	}
}

func TestSwarmReturnedReplacementRetainsStateAndDeliversChanges(t *testing.T) {
	root := t.TempDir()
	nonce := "codex"
	_, tasks := setupTasksDir(t, t.Name())
	writeTaskFile(t, tasks, "one.json", map[string]any{"id": "one", "title": "assigned task", "status": TaskStatusInProgress, "assigned_to": nonce})
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	events := []string{}

	refresh := &bridgeTestRefresher{events: &events}
	refresh.onReplace = func() {
		if err := CompleteTask(t.Name(), "one", nonce, "", map[string]any{"proof": "returned incumbent"}); err != nil {
			t.Errorf("complete real task: %v", err)
		}
	}
	refresh.onSecondArm = cancel
	cfg := BridgeConfig{TeamName: t.Name(), AgentHandle: nonce, AMQRoot: root, UsePoll: true, PollInterval: 20 * time.Millisecond}
	if err := runBridge(ctx, cfg, refresh); !errors.Is(err, context.Canceled) {
		t.Fatalf("runBridge = %v, want stop after the incumbent's next pass", err)
	}
	inbox, err := os.ReadDir(filepath.Join(root, "agents", nonce, "inbox", "new"))
	if err != nil {
		t.Fatal(err)
	}
	if len(inbox) != 1 {
		t.Fatalf("messages = %d, want exactly one update after returned replacement", len(inbox))
	}
	data, err := os.ReadFile(filepath.Join(root, "agents", nonce, "inbox", "new", inbox[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "task_completed") || !strings.Contains(string(data), "assigned task") {
		t.Fatalf("message = %s, want the transition made during returned Replace", data)
	}
}

func TestSwarmIdleRefreshRetriesFailedSettleBeforeCheck(t *testing.T) {
	root, _ := newFsnotifyFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	ctrl := &bridgeTestController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, settleErr: []error{errors.New("record refused")}}
	driver := &bridgeRefreshDriver{ctrl: ctrl, now: time.Now, logf: func(string, ...any) {}}
	ctrl.onCheck = func() {
		if !driver.settled {
			t.Error("idle refresh checked before its failed initial settle was retried")
		}
		cancel()
	}
	_, err := bridgeWithFsnotify(ctx, BridgeConfig{TeamName: t.Name(), AgentHandle: "codex", AMQRoot: root}, map[string]string{}, map[string]bool{}, driver, time.Millisecond)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if ctrl.settles != 2 || ctrl.checks != 1 || !driver.settled {
		t.Fatalf("settles/checks/settled = %d/%d/%v, want idle settle retry before first Check", ctrl.settles, ctrl.checks, driver.settled)
	}
}

func TestSwarmPollingStopsItsNormalTickerBeforeReplacement(t *testing.T) {
	events := []string{}
	refresh := &bridgeTestRefresher{events: &events}
	states, deps := map[string]string{}, map[string]bool{}
	replaced, err := bridgeWithPolling(t.Context(), BridgeConfig{PollInterval: time.Millisecond, AMQRoot: t.TempDir()}, states, deps, refresh)
	if err != nil || !replaced {
		t.Fatalf("poll = %v, %v, want normal stopped replacement boundary", replaced, err)
	}
	if !reflect.DeepEqual(events, []string{"settle", "arm", "replace"}) {
		t.Fatalf("events = %v, want arm, normal-stop then replacement", events)
	}
}

func TestSwarmRefreshUsesCurrentArgumentsAtReplacement(t *testing.T) {
	ctrl := &bridgeTestController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, replaceErr: errors.New("exec refused")}
	now := time.Now()
	logs := []string{}
	driver := &bridgeRefreshDriver{ctrl: ctrl, now: func() time.Time { return now }, argv: []string{"amq", "swarm", "bridge", "--me", "codex"}, env: []string{"HOME=scratch"}, logf: func(_ string, _ ...any) { logs = append(logs, "returned") }}
	if err := driver.settle(); err != nil {
		t.Fatal(err)
	}
	replace, err := driver.armReady()
	if err != nil || replace == nil {
		t.Fatalf("armReady = %v, %v", replace != nil, err)
	}
	replace()
	if ctrl.arms != 1 || ctrl.replaces != 1 || !reflect.DeepEqual(ctrl.argv, driver.argv) {
		t.Fatalf("replacement arm=%d exec=%d argv=%v want %v", ctrl.arms, ctrl.replaces, ctrl.argv, driver.argv)
	}
	if len(logs) != 1 {
		t.Fatalf("returned replacement lines = %d, want one", len(logs))
	}
	replace, err = driver.armReady()
	if err != nil || replace != nil {
		t.Fatalf("rate-limited replacement = %v, %v", replace != nil, err)
	}
}
