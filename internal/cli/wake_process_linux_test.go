//go:build linux

package cli

import (
	"context"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func linuxProcStatForTest(state string, flags uint64) string {
	fields := make([]string, 20)
	for i := range fields {
		fields[i] = "0"
	}
	fields[0] = state
	fields[6] = strconv.FormatUint(flags, 10)
	fields[19] = "123456"
	return "42 (amq wake ) with spaces) " + strings.Join(fields, " ")
}

func TestLinuxProcStartTokenHandlesParensInCommand(t *testing.T) {
	token, _, err := linuxProcIdentity(linuxProcStatForTest("S", 0))
	if err != nil {
		t.Fatalf("linuxProcIdentity: %v", err)
	}
	if token != "123456" {
		t.Fatalf("token = %q, want 123456", token)
	}
}

// PR 2804 r2: do_exit can leave stat state R with PF_EXITING set and exe gone.
func TestLinuxExitingProcessDoesNotHideLaunchRollout(t *testing.T) {
	oldParents, oldRollouts, oldInspect := codexProcessParentsForDiscovery, codexOpenRolloutsForDiscovery, inspectCodexNamingProcess
	t.Cleanup(func() {
		codexProcessParentsForDiscovery, codexOpenRolloutsForDiscovery, inspectCodexNamingProcess = oldParents, oldRollouts, oldInspect
	})
	const launchPID, ownerPID, exitingPID = 41, 42, 43
	owner := codexOpenRollout{HolderPID: ownerPID, Path: "/work/rollout.jsonl", Identity: codexFileIdentity{Device: 1, Inode: 2}}
	parentCalls, exitingInspections := 0, 0
	codexProcessParentsForDiscovery = func(context.Context) (map[int]int, error) {
		parentCalls++
		if parentCalls == 1 {
			return map[int]int{launchPID: 1, ownerPID: launchPID, exitingPID: launchPID}, nil
		}
		return map[int]int{launchPID: 1, ownerPID: launchPID}, nil
	}
	codexOpenRolloutsForDiscovery = func(_ context.Context, pid int) ([]codexOpenRollout, error) {
		if pid == ownerPID {
			return []codexOpenRollout{owner}, nil
		}
		if pid == exitingPID {
			return nil, os.ErrPermission
		}
		return nil, nil
	}
	inspectCodexNamingProcess = func(pid int) wakeProcessInfo {
		if pid == exitingPID {
			exitingInspections++
			if exitingInspections > 1 {
				token, state, err := linuxProcIdentity(linuxProcStatForTest("R", 0x4))
				return wakeProcessInfo{PID: pid, Running: err == nil && state != "Z" && state != "X", StartToken: token, BootID: "boot", InspectError: err}
			}
		}
		return wakeProcessInfo{PID: pid, Running: true, StartToken: "123456", BootID: "boot"}
	}
	got, err := codexStableDescendantRollouts(context.Background(), launchPID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []codexOpenRollout{owner}) {
		t.Fatalf("stable rollouts = %#v, want owner rollout", got)
	}
}
