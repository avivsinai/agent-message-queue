package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// LaunchRoot is a discovery hint. Opening the named trees and checking the
// live binding are still required before reconciliation.
type LaunchRoot struct {
	Session         string `json:"session"`
	Project         string `json:"project"`
	Root            string `json:"root"`
	ProjectIdentity string `json:"project_identity"`
	RootIdentity    string `json:"root_identity"`
	Problem         string `json:"-"`
}

const launchesDir = "launch-roots"

func hintName(root string) string {
	h := sha256.Sum256([]byte(root))
	return hex.EncodeToString(h[:]) + ".json"
}

func rememberLaunchRoot(req ReconcileRequest) error {
	home, err := amqhome.EnsureDir()
	if err != nil {
		return err
	}
	project, err := canonicalIdentity(req.ProjectRoot)
	if err != nil {
		return err
	}
	root, err := canonicalIdentity(req.Root.Base())
	if err != nil {
		return err
	}
	projectID, err := stableTreeIdentity(project)
	if err != nil {
		return err
	}
	rootID, err := stableTreeIdentityInfo(req.Root.FileInfo())
	if err != nil {
		return err
	}
	hint := LaunchRoot{Session: req.Session, Project: project, Root: root, ProjectIdentity: projectID, RootIdentity: rootID}
	data, err := json.Marshal(hint)
	if err != nil {
		return err
	}
	_, err = fsq.WriteStateFile(home, filepath.Join(launchesDir, hintName(hint.Root)), data, 0600)
	return err
}

func openLaunchIndex() (*fsq.DeliveryRoot, error) {
	home, err := amqhome.Dir()
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(home)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("AMQ home is not a directory")
	}
	if err := ownedfile.ValidatePathOwnership("AMQ home", home, info); err != nil {
		return nil, err
	}
	id, err := fsq.SnapshotDeliveryRoot(home)
	if err != nil {
		return nil, err
	}
	parent, err := fsq.OpenDeliveryRoot(home, id)
	if err != nil {
		return nil, err
	}
	defer func() { _ = parent.Close() }()
	if !os.SameFile(parent.FileInfo(), info) {
		return nil, errors.New("AMQ home changed")
	}
	dir, err := parent.OpenDirectChild(launchesDir)
	if err != nil {
		return nil, err
	}
	if err := ownedfile.ValidatePathOwnership("launch index", dir.Base(), dir.FileInfo()); err != nil {
		_ = dir.Close()
		return nil, err
	}
	return dir, nil
}

func forgetLaunchRoot(root string) error {
	dir, err := openLaunchIndex()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	canonical, err := canonicalIdentity(root)
	if err != nil {
		return err
	}
	if err = dir.Remove(hintName(canonical)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return dir.SyncDir(".")
}

// RegisteredLaunchRoots returns malformed entries as individual failures so
// one damaged record cannot prevent unrelated sessions from reopening.
func RegisteredLaunchRoots() ([]LaunchRoot, error) {
	dir, err := openLaunchIndex()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(".")
	if err != nil {
		return nil, err
	}
	var hints []LaunchRoot
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		hint, err := readLaunchRoot(dir, name)
		if err != nil {
			hint = LaunchRoot{Root: name, Problem: err.Error()}
		}
		hints = append(hints, hint)
	}
	return hints, nil
}

func readLaunchRoot(dir *fsq.DeliveryRoot, name string) (LaunchRoot, error) {
	var hint LaunchRoot
	f, info, err := dir.OpenRegularNoFollow(name)
	if err != nil {
		return hint, err
	}
	defer func() { _ = f.Close() }()
	if info.Mode().Perm() != 0600 || info.Size() > 1<<16 {
		return hint, fmt.Errorf("invalid launch hint permissions or size")
	}
	if err := ownedfile.ValidatePathOwnership("launch hint", name, info); err != nil {
		return hint, err
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<16)+1))
	if err != nil {
		return hint, err
	}
	if len(data) > 1<<16 {
		return hint, errors.New("launch hint too large")
	}
	if err = json.Unmarshal(data, &hint); err != nil {
		return hint, err
	}
	if hint.Session == "" || filepath.Base(hint.Root) != hint.Session || !filepath.IsAbs(hint.Root) || !filepath.IsAbs(hint.Project) || hintName(hint.Root) != name || hint.RootIdentity == "" || hint.ProjectIdentity == "" {
		return hint, errors.New("invalid launch root hint")
	}
	return hint, nil
}
