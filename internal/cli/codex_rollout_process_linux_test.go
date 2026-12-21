//go:build linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCodexRolloutHolderUsesLinuxStatClassification(t *testing.T) {
	oldStat, oldBoot := readCodexRolloutProcessStat, currentWakeBootID
	t.Cleanup(func() { readCodexRolloutProcessStat, currentWakeBootID = oldStat, oldBoot })
	bootID := "boot"
	currentWakeBootID = func() string { return bootID }
	before := wakeProcessInfo{PID: 43, Running: true, StartToken: "123456", BootID: "boot"}
	makeStat := func(state string, flags int, token string) string {
		fields := make([]string, 20)
		for i := range fields {
			fields[i] = "0"
		}
		fields[0], fields[6], fields[19] = state, strconv.Itoa(flags), token
		return "43 (codex ) with spaces) " + strings.Join(fields, " ")
	}
	for _, test := range []struct {
		name      string
		stat      string
		statError error
		boot      string
		want      bool
		wantError error
	}{
		{name: "live", stat: makeStat("R", 0, "123456"), want: true},
		{name: "zombie", stat: makeStat("Z", 0, "123456")},
		{name: "exited", stat: makeStat("X", 0, "123456")},
		{name: "exiting flag", stat: makeStat("R", 0x00000004, "123456")},
		{name: "reused", stat: makeStat("R", 0, "different")},
		{name: "different boot", stat: makeStat("R", 0, "123456"), boot: "other-boot"},
		{name: "unreadable boot", stat: makeStat("R", 0, "123456"), boot: "unreadable", wantError: errCodexThreadNotReady},
		{name: "gone", statError: os.ErrNotExist},
		{name: "no such process", statError: syscall.ESRCH},
		{name: "unreadable", statError: os.ErrPermission, wantError: os.ErrPermission},
		{name: "malformed", stat: "bad", wantError: errCodexThreadNotReady},
	} {
		t.Run(test.name, func(t *testing.T) {
			bootID = test.boot
			if bootID == "" {
				bootID = "boot"
			}
			currentWakeBootID = func() string {
				if bootID == "unreadable" {
					return ""
				}
				return bootID
			}
			readCodexRolloutProcessStat = func(int) ([]byte, error) { return []byte(test.stat), test.statError }
			got, err := codexStableRolloutHolder(before.PID, before)
			if got != test.want {
				t.Fatalf("stable = %v, want %v (error %v)", got, test.want, err)
			}
			if test.name == "malformed" {
				if err == nil {
					t.Fatal("malformed stat returned no error")
				}
			} else if !errors.Is(err, test.wantError) {
				t.Fatalf("error = %v, want %v", err, test.wantError)
			}
		})
	}
}

func TestCodexRolloutHolderClassifiesRealZombie(t *testing.T) {
	if os.Getenv("AMQ_TEST_CODEX_ZOMBIE") == "1" {
		fmt.Println("zombie")
		os.Exit(0)
	}
	child := exec.Command(os.Args[0], "-test.run=^TestCodexRolloutHolderClassifiesRealZombie$")
	child.Env = append(os.Environ(), "AMQ_TEST_CODEX_ZOMBIE=1")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Wait() }()
	var data []byte
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, _ = os.ReadFile("/proc/" + strconv.Itoa(child.Process.Pid) + "/stat")
		_, state, _, err := linuxCodexRolloutProcessIdentity(string(data))
		if err == nil && state == "Z" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child did not become a zombie: %s", data)
		}
		time.Sleep(time.Millisecond)
	}
	before := wakeProcessInfo{PID: child.Process.Pid, Running: true, StartToken: "not-the-child", BootID: "not-the-boot"}
	stable, err := codexStableRolloutHolder(child.Process.Pid, before)
	if err != nil || stable {
		t.Fatalf("real zombie stable = %v, %v; want exited", stable, err)
	}
	if child.ProcessState != nil {
		t.Fatal("child process was reaped before classification")
	}
}

func testCodexRolloutProcessStat(token, bootID string) string {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0], fields[19] = "R", token
	return "43 (codex-" + bootID + ") " + strings.Join(fields, " ")
}

func TestCodexStableProcessRolloutsRevalidatesIdentity(t *testing.T) {
	oldRollouts, oldInspect := codexOpenRolloutsForDiscovery, inspectCodexNamingProcess
	oldStat, oldBoot := readCodexRolloutProcessStat, currentWakeBootID
	oldParents := codexProcessParentsForDiscovery
	t.Cleanup(func() {
		codexOpenRolloutsForDiscovery, inspectCodexNamingProcess = oldRollouts, oldInspect
		readCodexRolloutProcessStat, currentWakeBootID = oldStat, oldBoot
		codexProcessParentsForDiscovery = oldParents
	})
	const launchPID, holderPID = 41, 43
	held := codexOpenRollout{HolderPID: holderPID, Path: "/work/rollout.jsonl", Identity: codexFileIdentity{Device: 1, Inode: 2}}
	before := wakeProcessInfo{PID: holderPID, Running: true, StartToken: "start", BootID: "boot"}
	codexOpenRolloutsForDiscovery = func(context.Context, int) ([]codexOpenRollout, error) { return []codexOpenRollout{held}, nil }
	inspectCodexNamingProcess = func(int) wakeProcessInfo { return before }
	currentWakeBootID = func() string { return "boot" }
	readCodexRolloutProcessStat = func(int) ([]byte, error) { return []byte(testCodexRolloutProcessStat("start", "boot")), nil }
	for _, test := range []struct {
		name          string
		otherHolder   bool
		firstParents  map[int]int
		secondParents map[int]int
		token         string
		boot          string
		want          []codexOpenRollout
	}{
		{name: "launch-owned stable", firstParents: map[int]int{launchPID: 1, holderPID: launchPID}, secondParents: map[int]int{launchPID: 1, holderPID: launchPID}, token: "start", boot: "boot", want: []codexOpenRollout{held}},
		{name: "other-holder survives reparenting", otherHolder: true, token: "start", boot: "boot", want: []codexOpenRollout{held}},
		{name: "launch-owned parent change", firstParents: map[int]int{launchPID: 1, holderPID: launchPID}, secondParents: map[int]int{launchPID: 1, holderPID: 1}, token: "start", boot: "boot"},
		{name: "start token replacement", firstParents: map[int]int{launchPID: 1, holderPID: launchPID}, secondParents: map[int]int{launchPID: 1, holderPID: launchPID}, token: "replacement", boot: "boot"},
		{name: "boot replacement", firstParents: map[int]int{launchPID: 1, holderPID: launchPID}, secondParents: map[int]int{launchPID: 1, holderPID: launchPID}, token: "start", boot: "other"},
		{name: "ancestry missing", firstParents: map[int]int{launchPID: 1, holderPID: 1}, secondParents: map[int]int{launchPID: 1, holderPID: 1}, token: "start", boot: "boot"},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			codexProcessParentsForDiscovery = func(context.Context) (map[int]int, error) {
				calls++
				if calls == 1 {
					return test.firstParents, nil
				}
				return test.secondParents, nil
			}
			readCodexRolloutProcessStat = func(int) ([]byte, error) { return []byte(testCodexRolloutProcessStat(test.token, test.boot)), nil }
			var got []codexOpenRollout
			var err error
			if test.otherHolder {
				got, err = codexStableProcessRollouts(context.Background(), 0, []int{holderPID}, false)
			} else {
				got, err = codexStableDescendantRollouts(context.Background(), launchPID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("rollouts = %#v, want %#v", got, test.want)
			}
		})
	}
}

// A live or uncertain holder after EACCES must retry; only proven exit skips it.
func TestCodexReadFailureReturnsNotReady(t *testing.T) {
	oldRollouts, oldInspect := codexOpenRolloutsForDiscovery, inspectCodexNamingProcess
	oldStat, oldBoot := readCodexRolloutProcessStat, currentWakeBootID
	oldParents := codexProcessParentsForDiscovery
	t.Cleanup(func() {
		codexOpenRolloutsForDiscovery, inspectCodexNamingProcess = oldRollouts, oldInspect
		readCodexRolloutProcessStat, currentWakeBootID = oldStat, oldBoot
		codexProcessParentsForDiscovery = oldParents
	})
	const launchPID, holderPID = 41, 43
	before := wakeProcessInfo{PID: holderPID, Running: true, StartToken: "start", BootID: "boot"}
	inspectCodexNamingProcess = func(int) wakeProcessInfo { return before }
	codexProcessParentsForDiscovery = func(context.Context) (map[int]int, error) {
		return map[int]int{launchPID: 1, holderPID: launchPID}, nil
	}
	codexOpenRolloutsForDiscovery = func(context.Context, int) ([]codexOpenRollout, error) { return nil, os.ErrPermission }
	currentWakeBootID = func() string { return "boot" }
	for _, test := range []struct {
		name string
		stat func(int) ([]byte, error)
		want error
	}{
		{name: "live", stat: func(int) ([]byte, error) { return []byte(testCodexRolloutProcessStat("start", "boot")), nil }, want: errCodexThreadNotReady},
		{name: "uncertain", stat: func(int) ([]byte, error) { return nil, os.ErrPermission }, want: errCodexThreadNotReady},
		{name: "exited", stat: func(int) ([]byte, error) { return nil, os.ErrNotExist }},
	} {
		t.Run(test.name, func(t *testing.T) {
			readCodexRolloutProcessStat = test.stat
			for _, otherHolder := range []bool{false, true} {
				var err error
				if otherHolder {
					_, err = codexStableProcessRollouts(context.Background(), 0, []int{holderPID}, false)
				} else {
					_, err = codexStableDescendantRollouts(context.Background(), launchPID)
				}
				if !errors.Is(err, test.want) || (test.want != nil && !errors.Is(err, os.ErrPermission)) {
					t.Fatalf("otherHolder=%v error = %v, want %v with read context", otherHolder, err, test.want)
				}
			}
		})
	}
}

func TestCodexUnreadableInspectionBeforeReadIsIgnored(t *testing.T) {
	oldParents, oldRollouts, oldInspect := codexProcessParentsForDiscovery, codexOpenRolloutsForDiscovery, inspectCodexNamingProcess
	t.Cleanup(func() {
		codexProcessParentsForDiscovery, codexOpenRolloutsForDiscovery, inspectCodexNamingProcess = oldParents, oldRollouts, oldInspect
	})
	const holderPID = 43
	codexProcessParentsForDiscovery = func(context.Context) (map[int]int, error) {
		return map[int]int{holderPID: 100}, nil
	}
	codexOpenRolloutsForDiscovery = func(context.Context, int) ([]codexOpenRollout, error) {
		t.Fatal("descriptor read followed an unavailable process inspection")
		return nil, nil
	}
	inspectCodexNamingProcess = func(pid int) wakeProcessInfo {
		return wakeProcessInfo{PID: pid, Running: true, InspectError: os.ErrPermission}
	}
	got, err := codexStableProcessRollouts(context.Background(), 0, []int{holderPID}, false)
	if err != nil || len(got) != 0 {
		t.Fatalf("unavailable inspection = %#v, %v; want no rollouts and no error", got, err)
	}
}
