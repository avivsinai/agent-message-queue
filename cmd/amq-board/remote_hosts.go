package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	boardusage "github.com/avivsinai/agent-message-queue/internal/board/usage"
)

const (
	maxRemoteHostConcurrency   = 8
	maxRemoteHostSnapshotBytes = 16 << 20 // 16 MiB cap per host snapshot
)

type remoteHostRunner func(ctx context.Context, argv []string) (stdout, stderr []byte, err error)

func execRemoteHostCommand(ctx context.Context, argv []string) ([]byte, []byte, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &limitedBuffer{buf: &stdout, limit: maxRemoteHostSnapshotBytes + 1}
	cmd.Stderr = &limitedBuffer{buf: &stderr, limit: 4096}
	err := cmd.Run()
	return stdout.Bytes(), stderr.Bytes(), err
}

// fetchRemoteUsageHosts pulls usage snapshots for each configured remote host
// that is due (at least 5 minutes since the last good reading, or after
// exponential failure backoff up to 30 minutes). Hosts not yet due reuse their
// previous record without opening a new connection.
func fetchRemoteUsageHosts(ctx context.Context, hosts []boardusage.RemoteHostConfig, prev []boardusage.RemoteHostRecord, now time.Time, runner remoteHostRunner) []boardusage.RemoteHostRecord {
	if len(hosts) == 0 {
		return nil
	}
	if runner == nil {
		runner = execRemoteHostCommand
	}
	now = now.UTC()
	prevByName := make(map[string]boardusage.RemoteHostRecord, len(prev))
	for _, r := range prev {
		prevByName[r.Name] = r
	}
	out := make([]boardusage.RemoteHostRecord, len(hosts))
	sem := make(chan struct{}, maxRemoteHostConcurrency)
	var wg sync.WaitGroup
	for i, host := range hosts {
		old, hasOld := prevByName[host.Name]
		if hasOld && !boardusage.ShouldPullRemoteHost(&old, now) {
			old.MaxAge = host.MaxAge
			out[i] = old
			continue
		}
		wg.Add(1)
		go func(idx int, cfg boardusage.RemoteHostConfig, prevRec boardusage.RemoteHostRecord) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[idx] = fetchOneRemoteHost(ctx, cfg, prevRec, now, runner)
		}(i, host, old)
	}
	wg.Wait()
	return out
}

func fetchOneRemoteHost(ctx context.Context, cfg boardusage.RemoteHostConfig, prev boardusage.RemoteHostRecord, now time.Time, runner remoteHostRunner) boardusage.RemoteHostRecord {
	rec := boardusage.RemoteHostRecord{
		Name:                cfg.Name,
		Status:              "unreachable",
		FetchedAt:           now,
		MaxAge:              cfg.MaxAge,
		ConsecutiveFailures: prev.ConsecutiveFailures + 1,
		NextAttemptAt:       boardusage.RemoteHostNextAttempt(now, prev.ConsecutiveFailures+1),
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = boardusage.DefaultRemoteHostTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	stdout, stderr, err := runner(runCtx, cfg.Command)
	if err != nil {
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			rec.Error = fmt.Sprintf("timed out after %s", timeout)
			return rec
		}
		detail := strings.TrimSpace(string(stderr))
		if detail != "" {
			if idx := strings.IndexByte(detail, '\n'); idx >= 0 {
				detail = strings.TrimSpace(detail[:idx])
			}
			rec.Error = detail
		} else {
			rec.Error = err.Error()
		}
		return rec
	}
	if len(stdout) > maxRemoteHostSnapshotBytes {
		rec.Error = fmt.Sprintf("snapshot exceeds %d bytes", maxRemoteHostSnapshotBytes)
		return rec
	}
	var snap boardusage.HostUsageSnapshot
	if err := json.Unmarshal(stdout, &snap); err != nil {
		rec.Error = fmt.Sprintf("invalid json: %v", err)
		return rec
	}
	if err := boardusage.VerifyHostUsageSnapshot(snap); err != nil {
		rec.Error = err.Error()
		return rec
	}
	rec.Snapshot = &snap
	rec.ConsecutiveFailures = 0
	rec.NextAttemptAt = boardusage.RemoteHostNextAttempt(now, 0)
	maxAge := cfg.MaxAge
	if maxAge <= 0 {
		maxAge = boardusage.DefaultRemoteHostMaxAge
	}
	if now.Sub(snap.SourceTime) > maxAge {
		rec.Status = "stale"
		rec.Error = fmt.Sprintf("source_time older than %s", maxAge)
	} else {
		rec.Status = "ok"
	}
	return rec
}

type limitedBuffer struct {
	buf   *bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	rem := l.limit - l.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

var _ io.Writer = (*limitedBuffer)(nil)
