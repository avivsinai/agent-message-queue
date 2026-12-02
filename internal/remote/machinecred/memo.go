package machinecred

import (
	"path/filepath"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
)

// Memo retains successfully listed agents and verified credentials. Its
// caller serializes the calls. Every read first checks the metadata of all
// paths that supplied the held answer; an unsettled or changed version reads
// the files and verifies them again. Grant windows are deliberately not
// memoized: callers still check Credential.Tag.Window at each use.
type Memo struct {
	home   string
	agents []string
	listed []memoVersion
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
func NewMemo(home string, verify func(agent, owner, conditions, sig string) (bodykey.AuthTag, error)) *Memo {
	check := checkTag
	if verify != nil {
		check = verify
	}
	return &Memo{home: home, loaded: map[string]memoCredential{}, verify: check}
}

func (m *Memo) root() string {
	return filepath.Join(m.home, "remote", "machine")
}

func (m *Memo) versions(paths []string) ([]memoVersion, bool) {
	versions := make([]memoVersion, 0, len(paths))
	for _, path := range paths {
		v, stable, err := fsq.LstatVersion(path, time.Now())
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

func (m *Memo) agentPaths(agent string) (dir, key, grant string) {
	dir = filepath.Join(m.root(), agent)
	return dir, filepath.Join(dir, keyFile), filepath.Join(dir, grantFile)
}

// Agents lists the enrolled keys, reusing a successful listing only while
// its root and agent-key versions are stable and equal.
func (m *Memo) Agents() ([]string, error) {
	if m.listed != nil && m.same(m.listed) {
		return slices.Clone(m.agents), nil
	}
	agents, err := Agents(m.home)
	if err != nil {
		return nil, err
	}
	paths := []string{filepath.Join(m.home, "remote"), m.root()}
	for _, agent := range agents {
		dir, key, _ := m.agentPaths(agent)
		paths = append(paths, dir, key)
	}
	versions, ok := m.versions(paths)
	if !ok {
		return agents, nil
	}
	m.agents, m.listed = slices.Clone(agents), versions
	return agents, nil
}

// Load reads and verifies an agent credential, reusing a successful answer
// only while the directory and both files have stable, equal versions.
func (m *Memo) Load(agent string) (Credential, error) {
	cached, found := m.loaded[agent]
	if found && m.listed != nil && slices.Contains(m.agents, agent) && m.same(m.listed) && m.same(cached.versions) {
		return cached.cred, nil
	}
	cred, err := load(m.home, agent, m.verify)
	if err != nil {
		delete(m.loaded, agent)
		return Credential{}, err
	}
	parent := filepath.Join(m.home, "remote")
	paths := []string{parent, m.root()}
	dir, key, grant := m.agentPaths(agent)
	paths = append(paths, dir, key, grant)
	versions, ok := m.versions(paths)
	if !ok {
		delete(m.loaded, agent)
		return cred, nil
	}
	m.loaded[agent] = memoCredential{cred: cred, versions: versions}
	return cred, nil
}
