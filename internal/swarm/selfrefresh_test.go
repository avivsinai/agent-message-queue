package swarm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

type bridgeTestController struct {
	decision   selfupgrade.Decision
	arms       int
	replaces   int
	settles    int
	argv       []string
	replaceErr error
}

func (f *bridgeTestController) Check(time.Time) selfupgrade.Decision { return f.decision }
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
	return nil
}

type bridgeTestRefresher struct {
	settles      int
	arms         int
	events       *[]string
	onSecondPass func()
}

func (f *bridgeTestRefresher) settle() error {
	f.settles++
	*f.events = append(*f.events, "settle")
	if f.settles == 2 && f.onSecondPass != nil {
		f.onSecondPass()
	}
	return nil
}
func (f *bridgeTestRefresher) armReady() (func(), error) {
	f.arms++
	*f.events = append(*f.events, "arm")
	return func() {
		*f.events = append(*f.events, "replace")
	}, nil
}

func TestSwarmConfiguredSwitchReachesRealController(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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
	replace, err := driver.armReady()
	if err != nil || replace != nil || ctrl.arms != 0 || ctrl.replaces != 0 {
		t.Fatalf("disabled decision = %v armed=%d replaced=%d error=%v", replace != nil, ctrl.arms, ctrl.replaces, err)
	}
}

func TestSwarmReturnedReplacementResetsTaskBaselineWithoutRedelivery(t *testing.T) {
	root := t.TempDir()
	nonce := "codex"
	_, tasks := setupTasksDir(t, "release")
	writeTasksJSON(t, tasks, []map[string]any{{"id": "one", "title": "already claimed", "status": TaskStatusInProgress, "assigned_to": nonce}})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events := []string{}
	refresh := &bridgeTestRefresher{events: &events, onSecondPass: cancel}
	cfg := BridgeConfig{TeamName: "release", AgentHandle: nonce, AMQRoot: root, UsePoll: true, PollInterval: time.Millisecond}
	if err := runBridge(ctx, cfg, refresh); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("runBridge = %v, want stop after returned replacement", err)
	}
	if refresh.settles != 2 || refresh.arms != 1 {
		t.Fatalf("settles/arms = %d/%d, want clean scans 2/1", refresh.settles, refresh.arms)
	}
	inbox, err := os.ReadDir(filepath.Join(root, "agents", nonce, "inbox", "new"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if len(inbox) != 0 {
		t.Fatalf("replacement re-delivered old task state: %d messages", len(inbox))
	}
	if !reflect.DeepEqual(events, []string{"settle", "arm", "replace", "settle"}) {
		t.Fatalf("lifecycle = %v, want poll before stop and replaced-image re-baseline", events)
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
	if !reflect.DeepEqual(events, []string{"arm", "replace"}) {
		t.Fatalf("events = %v, want arm, normal-stop then replacement", events)
	}
}

func TestSwarmRefreshUsesCurrentArgumentsAtReplacement(t *testing.T) {
	ctrl := &bridgeTestController{decision: selfupgrade.Decision{State: selfupgrade.StateReady}, replaceErr: errors.New("exec refused")}
	now := time.Now()
	logs := []string{}
	driver := &bridgeRefreshDriver{ctrl: ctrl, now: func() time.Time { return now }, argv: []string{"amq", "swarm", "bridge", "--me", "codex"}, env: []string{"HOME=scratch"}, logf: func(_ string, _ ...any) { logs = append(logs, "returned") }}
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
