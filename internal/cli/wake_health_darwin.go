//go:build darwin

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

func probeWakeHealthPlatform(root, me string, inspection wakeLockInspection) wakeHealthDecision {
	return probeWakeHealthPlatformContext(context.Background(), root, me, inspection)
}

func probeWakeHealthPlatformContext(ctx context.Context, root, me string, inspection wakeLockInspection) wakeHealthDecision {
	return probeWakeDelivery(ctx, root, me, inspection, nil)
}

// A non-nil check runs while the verified wake loop holds delivery. Older
// wakes omit the affirmative answer, so they cannot admit a stop.
func probeWakeDelivery(ctx context.Context, root, me string, inspection wakeLockInspection, check func()) wakeHealthDecision {
	unknown := func(detail string) wakeHealthDecision {
		return wakeHealthDecision{Status: wakeHealthUnknown, Detail: detail}
	}
	unresponsive := func(detail string) wakeHealthDecision {
		return wakeHealthDecision{Status: wakeHealthUnresponsive, Detail: detail}
	}
	if !inspection.Exists || inspection.Status != wakeLockValid ||
		!inspection.IdentityConfirmed || !inspection.Process.Running {
		return unknown("wake process is not live and identity-confirmed")
	}
	if inspection.Lock.HealthSchema != wakeHealthSchema {
		return unknown("wake does not advertise the health protocol")
	}
	expectedPath := wakeControlSocketPath(root, me, inspection.Lock.Generation)
	if inspection.Lock.ControlSocket != expectedPath {
		return unresponsive("wake health endpoint does not match the generation")
	}
	agentDir, err := openWakeDirectory(
		fsq.AgentBase(root, me),
		"wake health agent directory",
	)
	if err != nil {
		return unresponsive("wake health endpoint is unavailable")
	}
	defer func() { _ = agentDir.Close() }()
	name, err := darwinControlSocketName(agentDir, expectedPath)
	if err != nil {
		return unresponsive("wake health endpoint is unavailable")
	}
	timeout := wakeControlHealthTimeout
	if deadline, ok := ctx.Deadline(); ok {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return unresponsive("wake health probe exceeded its deadline")
		}
		if remaining < timeout {
			timeout = remaining
		}
	}
	until := time.Now().Add(timeout)
	conn, err := dialDarwinUnixAt(agentDir, name, timeout)
	if err != nil {
		return unresponsive("wake health endpoint is unresponsive")
	}
	defer func() { _ = conn.Close() }()
	if check != nil {
		peer, ok := conn.(*net.UnixConn)
		if !ok {
			return unknown("wake peer is not a local socket")
		}
		if pid, err := darwinPeerPID(peer); err != nil || pid != inspection.Lock.PID {
			return unknown("wake control peer changed")
		}
	}
	request := wakeControlHealthRequest{
		Generation:    inspection.Lock.Generation,
		Operation:     wakeControlHealthOperation,
		CheckDelivery: check != nil,
	}
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return unresponsive("wake health endpoint is unresponsive")
	}
	line, err := bufio.NewReader(io.LimitReader(conn, 4097)).ReadString('\n')
	if err != nil || len(line) > 4096 {
		return unresponsive("wake health endpoint is unresponsive")
	}
	var response wakeControlHealthResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &response); err != nil ||
		response.Generation != inspection.Lock.Generation ||
		(response.Status != "healthy" && response.Status != "degraded") {
		return unresponsive("wake health endpoint returned an invalid response")
	}
	detail := fmt.Sprintf("wake loop reports %s", response.Status)
	if check != nil && response.Status == wakeHealthHealthy && response.DeliveryIdle && ctx.Err() == nil && time.Now().Before(until) {
		check()
	}
	return wakeHealthDecision{Status: response.Status, Detail: detail, InputReadFact: response.InputReadFact}
}
