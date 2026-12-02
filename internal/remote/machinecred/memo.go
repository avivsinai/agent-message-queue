package machinecred

import (
	"path/filepath"
	"slices"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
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
func NewMemo(home string) *Memo {
	return &Memo{home: home, loaded: map[string]memoCredential{}, verify: checkTag}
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

// retained returns versions only when neither side of the actual read saw
// an unsettled or changed path. This never associates old bytes with new
// file versions after a read/write race.
func (m *Memo) retained(paths []string, before []memoVersion, beforeStable bool) []memoVersion {
	after, afterStable := m.versions(paths)
	if !beforeStable || !afterStable || !slices.Equal(before, after) {
		return nil
	}
	return before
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
	before, beforeStable := m.versions(paths)
	agents, err = Agents(m.home)
	if err != nil {
		return nil, err
	}
	versions := m.retained(paths, before, beforeStable)
	if beforeStable && versions == nil {
		// The first read was made across a change; return the fresh answer.
		agents, err = Agents(m.home)
		if err != nil {
			return nil, err
		}
	}
	if versions != nil {
		m.agents, m.listed = slices.Clone(agents), versions
	}
	return agents, nil
}

// Load reads and verifies an agent credential from its own root, directory,
// key and grant versions. It does not depend on an Agents result.
func (m *Memo) Load(agent string) (Credential, error) {
	cached, found := m.loaded[agent]
	if found && m.same(cached.versions) {
		return cached.cred, nil
	}
	// keyDir checks the agent name, its ancestors and its link format before
	// any credential read. Both key and grant readers reject links themselves.
	dir, err := keyDir(m.home, agent)
	if err != nil {
		delete(m.loaded, agent)
		return Credential{}, err
	}
	paths := []string{filepath.Join(m.home, "remote"), m.root(), dir, filepath.Join(dir, keyFile), filepath.Join(dir, grantFile)}
	before, beforeStable := m.versions(paths)
	cred, err := load(m.home, agent, m.verify)
	if err != nil {
		delete(m.loaded, agent)
		return Credential{}, err
	}
	versions := m.retained(paths, before, beforeStable)
	if beforeStable && versions == nil {
		// A changed or unsettled version was seen on both sides after a
		// previously stable start; read and verify the fresh answer.
		cred, err = load(m.home, agent, m.verify)
		if err != nil {
			delete(m.loaded, agent)
			return Credential{}, err
		}
		return cred, nil
	}
	if versions == nil {
		delete(m.loaded, agent)
		return cred, nil
	}
	m.loaded[agent] = memoCredential{cred: cred, versions: versions}
	return cred, nil
}
