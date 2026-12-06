package selfupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// State is the controller state exposed by Check and Status. Ready does not
// authorize stopping: a successful Arm must precede a refresh's normal stop.
type State string

const (
	StateNone        State = "none"
	StateReady       State = "ready"
	StateDisabled    State = "disabled"
	StateUnavailable State = "unavailable"
	StateHeld        State = "held"
)

// ErrNoArmedAttempt means a refresh was requested without a fresh matching
// arm recorded under this controller key. The caller must not stop for it.
var ErrNoArmedAttempt = errors.New("no fresh self-upgrade attempt is armed")

// Config identifies one long-running refresh instance. NoSelfUpgrade is the
// value of --no-self-upgrade at process start, not a hot-reload flag.
type Config struct {
	ProcessKey     string
	BinaryName     string
	RunningVersion string
	Locator        string
	StateDir       string
	NoSelfUpgrade  bool
	KillSwitch     func() (disabled bool, reason string)
	Logger         *log.Logger
}

// Decision describes one read-only check. Candidate is local execution
// evidence, not part of distributed status.
type Decision struct {
	State     State         `json:"state"`
	Reason    string        `json:"reason,omitempty"`
	Candidate ImageEvidence `json:"-"`
}

// Status describes candidate checking. WaitingOn is supplied by the process
// that owns its live work; Check never claims the process is idle.
type Status struct {
	Enabled          bool   `json:"enabled"`
	Eligible         bool   `json:"eligible,omitempty"`
	DisabledReason   string `json:"disabled_reason,omitempty"`
	Reason           string `json:"reason,omitempty"`
	RunningVersion   string `json:"running_version"`
	CandidateVersion string `json:"candidate_version,omitempty"`
	State            State  `json:"state"`
	WaitingOn        string `json:"waiting_on,omitempty"`
}

// Controller serializes live candidate/status observations and uses one
// close-on-exec lock per process key for every atomic attempt transition.
type Controller struct {
	mu         sync.Mutex
	locator    string
	statePath  string
	lockPath   string
	incumbent  ImageEvidence
	kill       *killSwitch
	killSource func() (bool, string)
	decision   Decision
	reason     string
	waiting    string
}

var (
	controllerExecutable       = os.Executable
	controllerCaptureImage     = CaptureImageEvidence
	controllerCaptureCandidate = CaptureImageEvidenceWithEmbeddedVersion
	controllerExecImage        = ExecImage
)

// NewController captures the running image once. It never uses the locator
// to reconstruct the version already running.
func NewController(config Config) *Controller {
	c := &Controller{kill: newKillSwitch(config.NoSelfUpgrade, config.Logger), killSource: config.KillSwitch}
	c.locator = config.Locator
	if c.locator == "" {
		c.locator = DefaultLocator()
	}
	var err error
	if config.Locator != "" {
		c.locator, err = canonicalControllerPath(c.locator)
	}
	stateDir, stateErr := canonicalControllerPath(config.StateDir)
	if err == nil {
		err = stateErr
	}
	if err == nil {
		c.statePath = filepath.Join(stateDir, ".selfupgrade."+config.ProcessKey+".json")
		c.lockPath = filepath.Join(stateDir, ".selfupgrade."+config.ProcessKey+".lock")
	}
	if c.reason = controllerConfigError(config); c.reason != "" {
		return c
	}
	if err != nil {
		c.reason = "resolve installed locator or state directory: " + err.Error()
		return c
	}
	c.incumbent, c.reason = c.captureRunning(config.BinaryName, config.RunningVersion)
	if c.reason == "" {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			c.reason = "prepare self-upgrade state directory: " + err.Error()
		}
	}
	return c
}

func controllerConfigError(config Config) string {
	if !ExecSupported() {
		return "unsupported on " + runtime.GOOS
	}
	key := strings.TrimSpace(config.ProcessKey)
	if key == "" || key != config.ProcessKey || strings.ContainsAny(key, `/\\\x00`) {
		return "process key is invalid"
	}
	if strings.TrimSpace(config.RunningVersion) == "" || strings.TrimSpace(config.RunningVersion) != config.RunningVersion {
		return "running image version is unavailable"
	}
	if config.Locator == "" && DefaultLocator() == "" {
		return "installed locator is unavailable"
	}
	return ""
}

func (c *Controller) captureRunning(binary, version string) (ImageEvidence, string) {
	resolved, err := controllerExecutable()
	if err != nil {
		return ImageEvidence{}, "resolve running image: " + err.Error()
	}
	evidence, err := controllerCaptureImage(resolved, version)
	if err != nil {
		return ImageEvidence{}, "capture running image: " + err.Error()
	}
	if binary != "" && filepath.Base(resolved) != binary {
		return ImageEvidence{}, "running image name differs from configured program"
	}
	if InStore(resolved) {
		recorded, err := InstalledImage()
		if err != nil {
			return ImageEvidence{}, "installed locator does not identify the running store image"
		}
		resolvedLocator, _, pathErr := controllerLocatorPath(c.locator)
		if pathErr != nil || resolvedLocator != recorded {
			return ImageEvidence{}, "installed locator differs from the running store image origin"
		}
	}
	return evidence, ""
}

// DefaultLocator finds the installed locator; it never starts a child or
// searches PATH. An argv0 path is made absolute once at process start.
func DefaultLocator() string {
	if InStore(mustControllerExecutable()) {
		recorded, err := InstalledImage()
		if err == nil {
			return recorded
		}
		return ""
	}
	if len(os.Args) > 0 && strings.ContainsRune(os.Args[0], os.PathSeparator) {
		if absolute, err := filepath.Abs(os.Args[0]); err == nil {
			return absolute
		}
		return ""
	}
	path, err := controllerExecutable()
	if err != nil {
		return ""
	}
	return path
}

func mustControllerExecutable() string {
	path, _ := controllerExecutable()
	return path
}

func canonicalControllerPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", errors.New("self-upgrade path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}

func controllerLocatorPath(locator string) (string, os.FileInfo, error) {
	before, err := os.Lstat(locator)
	if err != nil {
		return "", nil, err
	}
	resolved, err := filepath.EvalSymlinks(locator)
	if err != nil {
		return "", nil, err
	}
	resolved, err = canonicalControllerPath(resolved)
	if err != nil {
		return "", nil, err
	}
	after, err := os.Lstat(resolved)
	if err != nil {
		return "", nil, err
	}
	if before.Mode()&os.ModeSymlink == 0 && !os.SameFile(before, after) {
		return "", nil, errors.New("installed locator changed while resolving")
	}
	if after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() {
		return "", nil, errors.New("installed locator does not resolve to a regular image")
	}
	return resolved, after, nil
}

// Check reads a strictly newer candidate and the persistent refusal record.
// It makes no writes and does not claim an idle safe point.
func (c *Controller) Check(now time.Time) Decision {
	c.mu.Lock()
	defer c.mu.Unlock()
	decision := c.check(now)
	c.decision = decision
	return decision
}

func (c *Controller) check(now time.Time) Decision {
	if disabled, reason := c.switchState(); disabled {
		return Decision{State: StateDisabled, Reason: reason}
	}
	if c.reason != "" {
		return Decision{State: StateUnavailable, Reason: c.reason}
	}
	candidate, err := c.readCandidate()
	if err != nil {
		return Decision{State: StateUnavailable, Reason: "capture installed candidate: " + err.Error()}
	}
	if sameControllerContent(c.incumbent, candidate) || !VersionStrictlyNewer(c.incumbent.EmbeddedVersion, candidate.EmbeddedVersion) {
		return Decision{State: StateNone, Candidate: candidate}
	}
	release, err := lockControllerState(c.lockPath)
	if err != nil {
		return Decision{State: StateUnavailable, Candidate: candidate, Reason: "read attempt record: " + err.Error()}
	}
	state, readErr := readControllerState(c.statePath)
	closeErr := release.Close()
	if readErr == nil {
		readErr = closeErr
	}
	if readErr != nil {
		return Decision{State: StateUnavailable, Candidate: candidate, Reason: "read attempt record: " + readErr.Error()}
	}
	reason, held, err := controllerHeld(state, candidate, now)
	switch {
	case err != nil:
		return Decision{State: StateUnavailable, Candidate: candidate, Reason: err.Error()}
	case held:
		return Decision{State: StateHeld, Candidate: candidate, Reason: reason}
	default:
		return Decision{State: StateReady, Candidate: candidate, Reason: "strictly newer installed release is ready"}
	}
}

func (c *Controller) readCandidate() (ImageEvidence, error) {
	resolved, _, err := controllerLocatorPath(c.locator)
	if err != nil {
		return ImageEvidence{}, err
	}
	return controllerCaptureCandidate(resolved)
}

func sameControllerContent(first, second ImageEvidence) bool {
	return first.Size == second.Size && first.SHA256 == second.SHA256
}

func controllerHeld(state controllerState, candidate ImageEvidence, now time.Time) (string, bool, error) {
	if err := validateControllerState(state); err != nil {
		return "", false, err
	}
	if RefusedCandidatesContain(state.RefusedCandidates, candidate) {
		return "candidate was already refused", true, nil
	}
	fresh := 0
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.IsFutureUncertain(now) {
			return "", false, errors.New("replacement attempt timestamp is uncertain")
		}
		if attempt.Status == AttemptStatusAttempt && attempt.IsFresh(now) {
			fresh++
			if attempt.Matches(candidate) {
				return attempt.RefusalReason(), true, nil
			}
		}
	}
	if len(state.Attempts) == AttemptLimit && fresh == AttemptLimit {
		return "replacement attempt record holds eight fresh unresolved attempts", true, nil
	}
	return "", false, nil
}

// Arm checks the switch and eligibility and appends the exact candidate in
// one critical section. A fresh matching attempt is an automatic hold.
func (c *Controller) Arm(candidate ImageEvidence, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason != "" {
		return errors.New(c.reason)
	}
	if err := ValidateImageEvidence(candidate); err != nil {
		return fmt.Errorf("candidate evidence: %w", err)
	}
	if sameControllerContent(c.incumbent, candidate) || !VersionStrictlyNewer(c.incumbent.EmbeddedVersion, candidate.EmbeddedVersion) {
		return errors.New("candidate is not a strictly newer installed release")
	}
	release, err := lockControllerState(c.lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = release.Close() }()
	if disabled, reason := c.switchState(); disabled {
		return fmt.Errorf("self-upgrade is disabled: %s", reason)
	}
	state, err := readControllerState(c.statePath)
	if err != nil {
		return err
	}
	if reason, held, err := controllerHeld(state, candidate, now); err != nil || held {
		if err != nil {
			return err
		}
		return errors.New(reason)
	}
	state.Attempts, err = AddAttempt(state.Attempts, NewAttempt(candidate, now), now)
	if err != nil {
		return err
	}
	return writeControllerState(c.statePath, state)
}

// Replace acts only on a fresh matching arm. Every returned failure keeps
// the attempt as a hold. A verification refusal also bounds it explicitly.
func (c *Controller) Replace(now time.Time, argv, env []string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason != "" {
		return errors.New(c.reason)
	}
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("self-upgrade argv is empty")
	}
	release, err := lockControllerState(c.lockPath)
	if err != nil {
		return err
	}
	locked := true
	defer func() {
		if locked {
			_ = release.Close()
		}
	}()
	if disabled, reason := c.switchState(); disabled {
		return fmt.Errorf("self-upgrade is disabled: %s", reason)
	}
	state, err := readControllerState(c.statePath)
	if err != nil {
		return err
	}
	if !controllerHasArmedAttempt(state, now) {
		return ErrNoArmedAttempt
	}
	candidate, captureErr := c.readCandidate()
	if captureErr != nil || !controllerHasAttemptFor(state, candidate, now) {
		if captureErr == nil {
			captureErr = errors.New("installed locator holds a different image")
		}
		return fmt.Errorf("installed locator no longer holds an armed image: %w", captureErr)
	}
	if RefusedCandidatesContain(state.RefusedCandidates, candidate) {
		return errors.New("self-upgrade candidate was already refused")
	}
	locked = false
	execErr := controllerExecImage(candidate, argv, WithInstalledImage(env, c.locator))
	closeErr := release.Close()
	if execErr == nil {
		return closeErr
	}
	if errors.Is(execErr, ErrImageChangedWhileHashing) {
		return errors.Join(fmt.Errorf("self-upgrade candidate verification was inconclusive: %w", execErr), closeErr)
	}
	persistErr := c.rememberRefusal(candidate)
	return errors.Join(fmt.Errorf("self-upgrade candidate verification refused: %w", execErr), persistErr, closeErr)
}

func controllerHasArmedAttempt(state controllerState, now time.Time) bool {
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.IsFresh(now) {
			return true
		}
	}
	return false
}

func controllerHasAttemptFor(state controllerState, candidate ImageEvidence, now time.Time) bool {
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.Matches(candidate) && attempt.IsFresh(now) {
			return true
		}
	}
	return false
}

func (c *Controller) rememberRefusal(candidate ImageEvidence) error {
	state, err := readControllerState(c.statePath)
	if err != nil {
		return err
	}
	state.RefusedCandidates = RememberRefusal(state.RefusedCandidates, candidate)
	return writeControllerState(c.statePath, state)
}

// Settle matches captured running content and version, never the locator.
func (c *Controller) Settle(time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	release, err := lockControllerState(c.lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = release.Close() }()
	state, err := readControllerState(c.statePath)
	if err != nil {
		return err
	}
	for index := range state.Attempts {
		attempt := &state.Attempts[index]
		if attempt.Status == AttemptStatusAttempt && attempt.Candidate.SHA256 == c.incumbent.SHA256 &&
			attempt.Candidate.EmbeddedVersion == c.incumbent.EmbeddedVersion {
			attempt.Status = AttemptStatusSettled
			return writeControllerState(c.statePath, state)
		}
	}
	return nil
}

// Status is diagnostic, not permission to stop or replace a process.
func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	disabled, _ := c.switchState()
	status := Status{
		Enabled:          !disabled,
		Eligible:         c.reason == "" && !disabled,
		Reason:           c.decision.Reason,
		RunningVersion:   c.incumbent.EmbeddedVersion,
		CandidateVersion: c.decision.Candidate.EmbeddedVersion,
		State:            c.decision.State,
		WaitingOn:        c.waiting,
	}
	if disabled {
		status.State = StateDisabled
		status.DisabledReason = c.switchReason()
		status.Reason = status.DisabledReason
	} else if c.reason != "" {
		status.State = StateUnavailable
		status.Reason = c.reason
	} else if status.State == "" {
		status.State = StateNone
	}
	return status
}

// switchState tests the production file through the same two-value contract
// without changing process-wide HOME for a caller supplied live reader.
func (c *Controller) switchState() (bool, string) {
	if c.killSource != nil {
		return c.killSource()
	}
	return c.kill.read()
}

func (c *Controller) switchReason() string {
	if c.killSource != nil {
		_, reason := c.killSource()
		return reason
	}
	return c.kill.switchReason()
}

// SetWaitingOn records live work from the process's synchronized quiet
// predicates, not durable records recoverable by a normal stop.
func (c *Controller) SetWaitingOn(what string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting = what
}

type controllerState struct {
	Schema            int                `json:"schema"`
	RefusedCandidates []RefusedCandidate `json:"refused_candidates,omitempty"`
	Attempts          []Attempt          `json:"attempts,omitempty"`
}

func readControllerState(path string) (controllerState, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return controllerState{Schema: 1}, nil
	}
	if err != nil {
		return controllerState{}, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		return controllerState{}, errors.New("self-upgrade state is not a private regular file")
	}
	if err := ownedfile.ValidatePathOwnership("self-upgrade state", path, info); err != nil {
		return controllerState{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return controllerState{}, err
	}
	var state controllerState
	if err := json.Unmarshal(raw, &state); err != nil {
		return controllerState{}, err
	}
	return state, validateControllerState(state)
}

func validateControllerState(state controllerState) error {
	if state.Schema != 1 {
		return errors.New("self-upgrade state schema is invalid")
	}
	if len(state.RefusedCandidates) > RefusalLimit {
		return errors.New("self-upgrade refusal record exceeds its bound")
	}
	seen := make(map[RefusedCandidate]struct{}, len(state.RefusedCandidates))
	for _, candidate := range state.RefusedCandidates {
		if candidate.Platform != runtime.GOOS || candidate.Device == 0 || candidate.Inode == 0 || candidate.Size <= 0 ||
			!ValidSHA256(candidate.SHA256) || strings.TrimSpace(candidate.EmbeddedVersion) == "" ||
			strings.TrimSpace(candidate.EmbeddedVersion) != candidate.EmbeddedVersion {
			return errors.New("self-upgrade refusal identity is invalid")
		}
		if _, duplicate := seen[candidate]; duplicate {
			return errors.New("self-upgrade refusals contain a duplicate candidate")
		}
		seen[candidate] = struct{}{}
	}
	return ValidateAttempts(state.Attempts)
}

func writeControllerState(path string, state controllerState) error {
	if state.Schema == 0 {
		state.Schema = 1
	}
	if err := validateControllerState(state); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".selfupgrade-tmp-")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	writeErr := tmp.Chmod(0o600)
	if writeErr == nil {
		_, writeErr = tmp.Write(raw)
	}
	if writeErr == nil {
		writeErr = tmp.Sync()
	}
	if closeErr := tmp.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		return writeErr
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	return syncControllerDirectory(dir)
}
