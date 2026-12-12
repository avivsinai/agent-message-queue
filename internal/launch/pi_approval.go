package launch

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// appendPiApproval adds pi's process-local project approval only after an
// operator opt-in. A saved nearest denial wins, and an unreadable trust store
// fails closed. The trust store is never created or changed.
func (adapter *PiAdapter) appendPiApproval(argv []string, request PlanRequest) ([]string, error) {
	if !request.ApprovePi {
		return argv, nil
	}
	denied, err := piProjectExplicitlyDenied(request.Cwd)
	if err != nil {
		return nil, fmt.Errorf("read pi project trust: %w", err)
	}
	if denied {
		if adapter.logf != nil {
			adapter.logf("skipped pi approval for %s (seat %s): nearest trust entry is false", request.Cwd, request.Handle)
		}
		return argv, nil
	}
	if adapter.logf != nil {
		adapter.logf("trusted %s for pi (seat %s)", request.Cwd, request.Handle)
	}
	return append(argv, "--approve"), nil
}

func piProjectExplicitlyDenied(cwd string) (bool, error) {
	path, err := piTrustStorePath()
	if err != nil {
		return false, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var entries map[string]*bool
	if err := json.Unmarshal(data, &entries); err != nil {
		return false, fmt.Errorf("invalid trust store: %w", err)
	}
	if entries == nil {
		return false, errors.New("invalid trust store: expected an object")
	}
	current, err := canonicalPiTrustPath(cwd)
	if err != nil {
		return false, err
	}
	for {
		found := false
		trusted := false
		for key, decision := range entries {
			if decision == nil {
				continue
			}
			candidate, err := canonicalPiTrustPath(key)
			if err != nil {
				return false, err
			}
			if !piTrustPathsEqual(candidate, current) {
				continue
			}
			found = true
			trusted = *decision
			if !trusted {
				break // A conflicting saved denial always wins.
			}
		}
		if found {
			return !trusted, nil
		}
		parent := filepath.Dir(current)
		if parent == current {
			return false, nil
		}
		current = parent
	}
}

func piTrustStorePath() (string, error) {
	if dir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); dir != "" {
		absolute, err := filepath.Abs(dir)
		if err != nil {
			return "", err
		}
		return filepath.Join(absolute, "trust.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if home == "" {
		return "", errors.New("home directory is empty")
	}
	return filepath.Join(home, ".pi", "agent", "trust.json"), nil
}

func canonicalPiTrustPath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(absolute); err == nil {
		absolute = resolved
	}
	return filepath.Clean(absolute), nil
}

func piTrustPathsEqual(left, right string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(left, right)
	}
	return left == right
}
