package bridge

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

var ErrDialNotConfigured = errors.New("bridge dial is not configured")

var remotePathPattern = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)

// DialConfig is an operator-owned command used for one peer exchange. PATH is
// the operator's PATH at set time; service environments may not provide one.
type DialConfig struct {
	Root       string        `json:"root"`
	Peer       string        `json:"peer"`
	RemoteRoot string        `json:"remote_root"`
	RemoteBin  string        `json:"remote_bin"`
	Argv       []string      `json:"argv"`
	Path       string        `json:"path"`
	Timeout    time.Duration `json:"timeout"`
	Interval   time.Duration `json:"interval"`
}

func (cfg DialConfig) Validate() error {
	if !filepath.IsAbs(cfg.Root) || filepath.Clean(cfg.Root) != cfg.Root {
		return fmt.Errorf("dial root must be an absolute clean path")
	}
	if err := ValidateHost(cfg.Peer); err != nil {
		return fmt.Errorf("dial peer: %w", err)
	}
	if !remotePathPattern.MatchString(cfg.RemoteRoot) || !strings.HasPrefix(cfg.RemoteRoot, "/") {
		return fmt.Errorf("remote root must be absolute and contain no whitespace or shell metacharacters")
	}
	if !remotePathPattern.MatchString(cfg.RemoteBin) || !strings.HasPrefix(cfg.RemoteBin, "/") {
		return fmt.Errorf("remote binary must be absolute and contain no whitespace or shell metacharacters")
	}
	if len(cfg.Argv) == 0 || !filepath.IsAbs(cfg.Argv[0]) || filepath.Clean(cfg.Argv[0]) != cfg.Argv[0] {
		return fmt.Errorf("dial executable must be an absolute clean path")
	}
	for _, arg := range cfg.Argv[1:] {
		if strings.IndexByte(arg, 0) >= 0 {
			return fmt.Errorf("dial argument contains NUL")
		}
	}
	if cfg.Timeout <= 0 || cfg.Interval <= 0 {
		return fmt.Errorf("dial timeout and interval must be positive")
	}
	return nil
}

func DialConfigPath(root, peer string) (string, error) {
	if err := ValidateHost(peer); err != nil {
		return "", fmt.Errorf("dial peer: %w", err)
	}
	dir, err := dialConfigDir(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, peer+".json"), nil
}

func dialConfigDir(root string) (string, error) {
	// Read-only: resolving the path must never create the user home. Writes
	// go through SaveDialConfig and ClearDialConfig, which create it.
	home, err := amqhome.Dir()
	if err != nil {
		return "", err
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(filepath.Clean(absolute)))
	return filepath.Join(home, "bridge-dial", hex.EncodeToString(key[:])), nil
}

// SavedDial names one saved command: the queue path it was saved for and its
// peer.
type SavedDial struct{ Root, Peer string }

// SavedDials lists the commands saved for the queue at root, under each path
// that reaches it. A record is stored by the path as typed, so a command saved
// through a symlink is not in the directory of the resolved path. A record of
// another path counts only if it is readable and names this same directory.
func SavedDials(root string) ([]SavedDial, error) {
	own, err := dialConfigDir(root)
	if err != nil {
		return nil, err
	}
	queue, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	dirs, err := os.ReadDir(filepath.Dir(own))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var saved []SavedDial
	for _, dir := range dirs {
		path := filepath.Join(filepath.Dir(own), dir.Name())
		entries, err := os.ReadDir(path)
		if err != nil {
			if path == own {
				return nil, err
			}
			continue
		}
		for _, entry := range entries {
			peer, ok := strings.CutSuffix(entry.Name(), ".json")
			if !ok || entry.IsDir() || ValidateHost(peer) != nil {
				continue
			}
			from := root
			if path != own {
				if from = savedDialRoot(filepath.Join(path, entry.Name())); from == "" {
					continue
				}
				if info, err := os.Stat(from); err != nil || !os.SameFile(info, queue) {
					continue
				}
			}
			saved = append(saved, SavedDial{Root: from, Peer: peer})
		}
	}
	return saved, nil
}

func savedDialRoot(path string) string {
	file, _, err := fsq.OpenRegularNoFollow(path)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	var cfg DialConfig
	if err := json.NewDecoder(io.LimitReader(file, maxEnqueueConfigSize)).Decode(&cfg); err != nil || !filepath.IsAbs(cfg.Root) {
		return ""
	}
	return cfg.Root
}

func SaveDialConfig(cfg DialConfig) (string, error) {
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	path, err := DialConfigPath(cfg.Root, cfg.Peer)
	if err != nil {
		return "", err
	}
	if _, err := amqhome.EnsureDir(); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if _, err := fsq.WriteStateFile(filepath.Dir(path), filepath.Base(path), append(body, '\n'), 0o600); err != nil {
		return "", err
	}
	return path, nil
}

func LoadDialConfig(root, peer string) (DialConfig, error) {
	path, err := DialConfigPath(root, peer)
	if err != nil {
		return DialConfig{}, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return DialConfig{}, ErrDialNotConfigured
	}
	if err != nil {
		return DialConfig{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return DialConfig{}, fmt.Errorf("dial config must be a regular mode-0600 file without symlinks")
	}
	file, _, err := fsq.OpenRegularNoFollow(path)
	if err != nil {
		return DialConfig{}, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxEnqueueConfigSize+1))
	if err != nil {
		return DialConfig{}, err
	}
	if len(data) > maxEnqueueConfigSize {
		return DialConfig{}, fmt.Errorf("dial config exceeds %d bytes", maxEnqueueConfigSize)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cfg DialConfig
	if err := dec.Decode(&cfg); err != nil {
		return DialConfig{}, fmt.Errorf("parse dial config: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return DialConfig{}, fmt.Errorf("dial config has trailing JSON")
	}
	absolute, _ := filepath.Abs(root)
	if cfg.Root != filepath.Clean(absolute) || cfg.Peer != peer {
		return DialConfig{}, fmt.Errorf("dial config does not match its root and peer")
	}
	if err := cfg.Validate(); err != nil {
		return DialConfig{}, err
	}
	return cfg, nil
}

func ClearDialConfig(root, peer string) error {
	path, err := DialConfigPath(root, peer)
	if err != nil {
		return err
	}
	if _, err := amqhome.EnsureDir(); err != nil {
		return err
	}
	if err := os.Remove(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else {
		return err
	}
}

// NewDialConfig resolves the executable now, before a service can run with a
// different or empty PATH.
func NewDialConfig(root, peer, remoteRoot, remoteBin string, argv []string, timeout, interval time.Duration) (DialConfig, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return DialConfig{}, fmt.Errorf("dial command is required")
	}
	path := os.Getenv("PATH")
	resolved, err := exec.LookPath(argv[0])
	if err != nil {
		return DialConfig{}, fmt.Errorf("resolve dial executable: %w", err)
	}
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return DialConfig{}, err
	}
	cfg := DialConfig{Root: filepath.Clean(absoluteRoot), Peer: peer, RemoteRoot: remoteRoot, RemoteBin: remoteBin,
		Argv: append([]string{resolved}, argv[1:]...), Path: path, Timeout: timeout, Interval: interval}
	if err := cfg.Validate(); err != nil {
		return DialConfig{}, err
	}
	return cfg, nil
}

func (cfg DialConfig) String() string {
	var out bytes.Buffer
	fmt.Fprintf(&out, "peer=%s remote_root=%s remote_bin=%s timeout=%s interval=%s\n", cfg.Peer, cfg.RemoteRoot, cfg.RemoteBin, cfg.Timeout, cfg.Interval)
	fmt.Fprintf(&out, "argv=%s\n", strings.Join(cfg.Argv, " "))
	return out.String()
}
