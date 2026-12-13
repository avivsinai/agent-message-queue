package main

import (
	"context"
	"encoding/json"
	"fmt"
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
func trackerReachable(dir string) func(context.Context, string) bool {
	return func(ctx context.Context, name string) bool {
		if fsq.ValidateHandle(name) != nil {
			return false
		}
		return checkTracker(ctx, dir, name, true) == nil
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
	cmd := exec.CommandContext(ctx, "git", "ls-remote", "--", u.String(), "HEAD")
	cmd.Dir = string(filepath.Separator)
	cmd.Env = append(workspace.StableGitEnvironment(os.Environ()), "GIT_ALLOW_PROTOCOL=ssh:https",
		"GIT_SSH_COMMAND=ssh -o BatchMode=yes -o StrictHostKeyChecking=yes -o UpdateHostKeys=no")
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("TRACKER_UNAVAILABLE: cannot reach the configured tracker remote")
	}
	return nil
}
