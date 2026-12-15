package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
)

// The authenticated peer may select a configured name, never an address.
func trackerReachable(dir string) func(context.Context, string) error {
	return func(ctx context.Context, name string) error {
		if name == "" {
			return nil
		}
		if fsq.ValidateHandle(name) != nil {
			return fmt.Errorf("TRACKER_UNAVAILABLE: invalid configured tracker name")
		}
		return checkTracker(ctx, dir, name, true)
	}
}

func (s planScope) checkTracker(ctx context.Context, dir string) error {
	if s.Tracker.Kind == "none" {
		return nil
	}
	return checkTracker(ctx, dir, s.Tracker.Remote, false)
}

func checkTracker(ctx context.Context, dir, remote string, verifyRemote bool) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := []string{"--readonly", "--sandbox", "--json"}
	if remote == "" {
		args = append(args, "list", "--brief", "--limit", "1")
	} else {
		args = append(args, "dolt", "remote", "list")
	}
	cmd := exec.CommandContext(ctx, "bd", args...)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	if info, err := os.Lstat(filepath.Join(dir, ".beads")); err != nil || !info.IsDir() {
		return fmt.Errorf("TRACKER_UNAVAILABLE: expected the registered workspace to own its tracker")
	}
	for _, pair := range os.Environ() {
		if !strings.HasPrefix(pair, "BEADS_") && !strings.HasPrefix(pair, "BD_") && !strings.HasPrefix(pair, "GIT_") {
			cmd.Env = append(cmd.Env, pair)
		}
	}
	raw, err := cmd.Output()
	if err != nil && trackerSchemaMismatch(err) {
		return fmt.Errorf("TRACKER_SCHEMA_MISMATCH: upgrade bd on the host with the incompatible tracker")
	}
	if remote == "" {
		var rows []json.RawMessage
		if err != nil || json.Unmarshal(raw, &rows) != nil || rows == nil {
			return fmt.Errorf("TRACKER_UNAVAILABLE: cannot inspect the workspace tracker")
		}
		if len(rows) != 0 {
			return fmt.Errorf("TRACKER_HOST_LOCAL: open items require a shared tracker remote")
		}
		return nil
	}
	var remotes []struct{ Name, URL string }
	if err != nil || json.Unmarshal(raw, &remotes) != nil || remotes == nil {
		return fmt.Errorf("TRACKER_UNAVAILABLE: cannot inspect the workspace tracker")
	}
	for _, r := range remotes {
		if r.Name == remote {
			if verifyRemote {
				return checkTrackerRemote(ctx, r.URL)
			}
			return nil
		}
	}
	return fmt.Errorf("TRACKER_UNAVAILABLE: configure the declared tracker remote")
}

// bd 1.4 emits this JSON shape when its schema is older than the store's.
// Do not infer compatibility from human-readable diagnostics or error codes.
func trackerSchemaMismatch(err error) bool {
	var exitErr *exec.ExitError
	// Output retains at most 32 KiB from each end; longer reports are truncated.
	if !errors.As(err, &exitErr) || len(exitErr.Stderr) > 64<<10 {
		return false
	}
	var diagnostic struct {
		SchemaVersion int `json:"schema_version"`
		SchemaSkew    *struct {
			Current  *int64 `json:"current_version"`
			Required *int64 `json:"required_version"`
		} `json:"schema_skew"`
	}
	dec := json.NewDecoder(bytes.NewReader(exitErr.Stderr))
	return dec.Decode(&diagnostic) == nil && dec.Decode(&struct{}{}) == io.EOF &&
		diagnostic.SchemaVersion == 1 && diagnostic.SchemaSkew != nil &&
		diagnostic.SchemaSkew.Current != nil && diagnostic.SchemaSkew.Required != nil &&
		*diagnostic.SchemaSkew.Current > *diagnostic.SchemaSkew.Required
}

// The peer names a remote, never a URL. Only the local tracker supplies
// the transport address. Do not inherit repo-local Git helpers or print
// the remote URL, credentials or diagnostic output.
func checkTrackerRemote(ctx context.Context, address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("TRACKER_UNAVAILABLE: invalid configured tracker URL")
	}
	switch u.Scheme {
	case "git+ssh":
		u.Scheme = "ssh"
	case "ssh", "https":
	default:
		return fmt.Errorf("TRACKER_UNAVAILABLE: expected a Git SSH or HTTPS tracker remote")
	}
	if _, hasPassword := u.User.Password(); hasPassword || u.Scheme == "https" && u.User != nil {
		return fmt.Errorf("TRACKER_UNAVAILABLE: use a tracker URL without embedded credentials")
	}
	if !workspace.ZapTrackerRemoteReachable(ctx, u.String()) {
		return fmt.Errorf("TRACKER_UNAVAILABLE: cannot reach the configured tracker remote")
	}
	return nil
}
