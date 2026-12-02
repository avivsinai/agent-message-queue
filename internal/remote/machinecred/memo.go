package machinecred

import (
	"path/filepath"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// Memo retains verified credentials for agents in the latest successful
// listing, which it does not hold. Its
// caller serializes the calls. Every read first checks the metadata of all
// paths that supplied the held answer; an unsettled or changed version reads
// the files and verifies them again. Grant windows are deliberately not
// memoized: callers still check Credential.Tag.Window at each use.
type Memo struct {
	home   string
	loaded map[string]memoCredential
	verify grantVerifier
}

type memoVersion struct {
	path string
	v    fsq.FileVersion
}

type memoCredential struct {
	cred     Credential
	versions []memoVersion
}

// NewMemo returns a memo for the credentials below home.
func NewMemo(home string) *Memo {
	return &Memo{home: home, loaded: map[string]memoCredential{}, verify: checkTag}
}

// Retain forgets every held answer whose agent is not in agents.
func (m *Memo) Retain(agents []string) {
	keep := make(map[string]bool, len(agents))
	for _, agent := range agents {
		keep[agent] = true
	}
	for held := range m.loaded {
		if !keep[held] {
			delete(m.loaded, held)
		}
	}
}

func (m *Memo) root() string {
	return filepath.Join(m.home, "remote", "machine")
}

func (m *Memo) versions(paths []string) ([]memoVersion, bool) {
	versions := make([]memoVersion, 0, len(paths))
	now := time.Now()
	for _, path := range paths {
		v, stable, err := fsq.LstatVersion(path, now)
		if err != nil || !stable {
			return nil, false
		}
		versions = append(versions, memoVersion{path: path, v: v})
	}
	return versions, true
}

func (m *Memo) same(versions []memoVersion) bool {
	now := time.Now()
	for _, saved := range versions {
		v, stable, err := fsq.LstatVersion(saved.path, now)
		if err != nil || !stable || v != saved.v {
			return false
		}
	}
	return true
}

// Load reads and verifies an agent credential from its own root, directory,
// key and grant versions. A stable initial version whose paths did not change
// while being read may retain the answer; otherwise the next call reads again.
func (m *Memo) Load(agent string) (Credential, error) {
	cached, found := m.loaded[agent]
	if found && m.same(cached.versions) {
		return cached.cred, nil
	}
	delete(m.loaded, agent)
	dir, err := keyDir(m.home, agent)
	if err != nil {
		return Credential{}, err
	}
	paths := []string{filepath.Join(m.home, "remote"), m.root(), dir, filepath.Join(dir, keyFile), filepath.Join(dir, grantFile)}
	before, ok := m.versions(paths)
	cred, err := load(m.home, agent, m.verify)
	if err != nil {
		return Credential{}, err
	}
	if ok && m.same(before) {
		m.loaded[agent] = memoCredential{cred: cred, versions: before}
	}
	return cred, nil
}
