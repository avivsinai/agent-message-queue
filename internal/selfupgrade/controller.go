package selfupgrade

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
)

// State is a controller observation, not permission to stop a process.
type State string

const (
	StateNone        State = "none"
	StateReady       State = "ready"
	StateDisabled    State = "disabled"
	StateUnavailable State = "unavailable"
	StateHeld        State = "held"
)

// ErrHandoffUnreadable differs from an ordinary exit: the handoff record
// cannot be read or validated. Its errors.Is classification preserves the
// underlying filesystem or validation error.
var ErrHandoffUnreadable = errors.New("self-upgrade handoff record is unreadable")

// ErrNoArmedAttempt means the single refresh hand-off is not present.
var ErrNoArmedAttempt = errors.New("no self-upgrade hand-off is armed")

// Config holds restart-scoped identity and logging for one refresh owner.
type Config struct {
	ProcessKey     string
	BinaryName     string
	RunningVersion string
	Locator        string
	StateDir       string
	NoSelfUpgrade  bool
	Logger         *log.Logger
}

// Decision's candidate remains local execution evidence, never IPC status.
type Decision struct {
	State     State         `json:"state"`
	Reason    string        `json:"reason,omitempty"`
	Candidate ImageEvidence `json:"-"`
}

// Status describes an endpoint's refresh observation and its live-work wait.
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

type controllerObservation struct {
	path      string
	info      os.FileInfo
	candidate ImageEvidence
}

// Controller guards its process-local observations. Only Arm, Replace and
// Settle publish the single armed hand-off and the bounded attempt record.
type Controller struct {
	mu             sync.Mutex
	locator        string
	statePath      string
	lockPath       string
	incumbent      ImageEvidence
	runningVersion string
	kill           *KillSwitch
	last           *controllerObservation
	decision       Decision
	reason         string
	waiting        string
	logger         *log.Logger
}

var (
	controllerExecutable       = os.Executable
	controllerCaptureImage     = captureRunningImage
	controllerCaptureCandidate = captureControllerCandidate
	controllerExecImage        = ExecImage
	controllerInvocation       = invocationLocator(os.Args)
)

func invocationLocator(args []string) string {
	if len(args) == 0 || !strings.ContainsRune(args[0], os.PathSeparator) {
		return ""
	}
	path, err := filepath.Abs(args[0])
	if err != nil {
		return ""
	}
	return filepath.Clean(path)
}

func NewController(config Config) *Controller {
	logger := config.Logger
	if logger == nil {
		logger = log.New(os.Stderr, "self-upgrade: ", 0)
	}
	c := &Controller{kill: NewKillSwitch(config.NoSelfUpgrade, logger), runningVersion: config.RunningVersion, logger: logger}
	c.reason = controllerConfigError(config)
	if c.reason != "" {
		return c
	}
	explicit := config.Locator != ""
	c.locator = config.Locator
	if c.locator == "" {
		c.locator = DefaultLocator()
	}
	var err error
	if c.locator, err = canonicalControllerPath(c.locator); err != nil {
		c.reason = "resolve installed locator: " + err.Error()
		c.logger.Print(c.reason)
		return c
	}
	stateDir, err := canonicalControllerPath(config.StateDir)
	if err != nil {
		c.reason = "resolve self-upgrade state directory: " + err.Error()
		return c
	}
	c.statePath, c.lockPath = StatePaths(stateDir, config.ProcessKey)
	c.incumbent, c.reason = c.captureRunning(config.BinaryName, config.RunningVersion, explicit)
	return c
}

// CheckInstalledRefresh reports whether the named running process will take
// the installed image at its next refresh pass. Config.RunningVersion is the
// running publisher's version, not the inspecting command's version. The check
// reads the same candidate and held-attempt evidence as Controller.Check and
// creates no files.
func CheckInstalledRefresh(config Config, publisherCapable bool, now time.Time) Decision {
	if !publisherCapable {
		return Decision{State: StateNone, Reason: "running publisher predates self-refresh"}
	}
	logger := config.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	c := &Controller{
		kill:           NewKillSwitch(config.NoSelfUpgrade, logger),
		runningVersion: config.RunningVersion,
		logger:         logger,
	}
	c.incumbent.EmbeddedVersion = config.RunningVersion
	c.reason = controllerConfigError(config)
	if c.reason != "" {
		return c.check(now)
	}
	c.locator = config.Locator
	if c.locator == "" {
		c.locator = DefaultLocator()
	}
	var err error
	if c.locator, err = canonicalControllerPath(c.locator); err != nil {
		c.reason = "resolve installed locator: " + err.Error()
		return c.check(now)
	}
	stateDir, err := canonicalControllerPath(config.StateDir)
	if err != nil {
		c.reason = "resolve self-upgrade state directory: " + err.Error()
		return c.check(now)
	}
	c.statePath, c.lockPath = StatePaths(stateDir, config.ProcessKey)
	return c.check(now)
}

// StatePaths names the controller record and attempt lock for one process.
// Callers removing a stopped process's records must use this same key.
func StatePaths(stateDir, processKey string) (state, lock string) {
	base := filepath.Join(stateDir, ".selfupgrade."+processKey)
	return base + ".json", base + ".lock"
}

func controllerConfigError(config Config) string {
	if !ExecSupported() {
		return "unsupported on " + runtime.GOOS
	}
	if !validControllerKey(config.ProcessKey) {
		return "process key is invalid"
	}
	if strings.TrimSpace(config.RunningVersion) == "" || strings.TrimSpace(config.RunningVersion) != config.RunningVersion {
		return "running image version is unavailable"
	}
	return ""
}

func validControllerKey(key string) bool {
	if key == "" || key[0] == '.' || key[0] == '-' || strings.Contains(key, "..") {
		return false
	}
	for _, ch := range key {
		if (ch < 'a' || ch > 'z') && (ch < '0' || ch > '9') && ch != '.' && ch != '-' && ch != '_' {
			return false
		}
	}
	return true
}

func (c *Controller) captureRunning(binary, version string, explicitLocator bool) (ImageEvidence, string) {
	path, err := controllerExecutable()
	if err != nil {
		return ImageEvidence{}, "resolve running image: " + err.Error()
	}
	resolved, evidence, err := controllerCaptureImage(path, version)
	if err != nil {
		return ImageEvidence{}, "capture running image: " + err.Error()
	}
	if binary != "" && filepath.Base(resolved) != binary {
		return ImageEvidence{}, "running image name differs from configured program"
	}
	if InStore(resolved) {
		recorded, err := InstalledImage()
		if err == nil && filepath.Clean(recorded) == filepath.Clean(c.locator) {
			return evidence, ""
		}
		if explicitLocator {
			located, _, err := controllerLocatorPath(c.locator)
			if err != nil {
				return ImageEvidence{}, "running from the version store without its installed locator"
			}
			matched, err := StoredCopyOf(resolved, located)
			if err != nil || !matched {
				return ImageEvidence{}, "running from the version store without its installed locator"
			}
			return evidence, ""
		}
		reason := "running from the version store without its installed locator"
		if c.logger != nil {
			c.logger.Print(reason)
		}
		return ImageEvidence{}, reason
	}
	if explicitLocator {
		located, _, err := controllerLocatorPath(c.locator)
		if err != nil {
			return ImageEvidence{}, err.Error()
		}
		if located != resolved {
			return ImageEvidence{}, "installed locator does not name the running image"
		}
	}
	return evidence, ""
}

type controllerCandidateCapture struct {
	evidence ImageEvidence
	info     os.FileInfo
}

func captureControllerCandidate(path string) (controllerCandidateCapture, error) {
	file, before, err := openImageEvidenceFile(path)
	if err != nil {
		return controllerCandidateCapture{}, err
	}
	defer func() { _ = file.Close() }()
	version, err := ReadEmbeddedVersionFromOpenFile(file)
	if err != nil {
		return controllerCandidateCapture{}, err
	}
	evidence, err := CaptureImageEvidenceFromOpenFile(file, path, version, ImageMethodPathnameObserved)
	if err != nil {
		return controllerCandidateCapture{}, err
	}
	after, err := file.Stat()
	if err != nil || !sameControllerObservationInfo(before, after) {
		return controllerCandidateCapture{}, ErrImageChangedWhileHashing
	}
	return controllerCandidateCapture{evidence: evidence, info: before}, nil
}

func resolveControllerLocator(path string) (string, error) {
	resolved, _, err := controllerLocatorPath(path)
	return resolved, err
}

// DefaultLocator finds the candidate locator without PATH search or child exec.
func DefaultLocator() string {
	path, err := controllerExecutable()
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	if InStore(path) {
		recorded, err := InstalledImage()
		if err != nil {
			return ""
		}
		return recorded
	}
	if controllerInvocation != "" {
		return controllerInvocation
	}
	path, err = controllerExecutable()
	if err != nil {
		return ""
	}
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
	_, err := os.Lstat(locator)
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
	if after.Mode()&os.ModeSymlink != 0 || !after.Mode().IsRegular() {
		return "", nil, errors.New("installed locator does not resolve to a regular image")
	}
	return resolved, after, nil
}

// Check may memoize read-only evidence. Neither NewController nor Check
// creates a directory, lock file or state file.
func (c *Controller) Check(now time.Time) Decision {
	c.mu.Lock()
	defer c.mu.Unlock()
	decision := c.check(now)
	c.decision = decision
	return decision
}

func (c *Controller) check(now time.Time) Decision {
	if off, reason := c.kill.Off(); off {
		return Decision{State: StateDisabled, Reason: reason}
	}
	if c.reason != "" {
		return Decision{State: StateUnavailable, Reason: c.reason}
	}
	resolved, info, err := controllerLocatorPath(c.locator)
	if err != nil {
		c.last = nil
		return Decision{State: StateUnavailable, Reason: "resolve installed locator: " + err.Error()}
	}
	var candidate ImageEvidence
	if c.last != nil && c.last.path == resolved && sameControllerObservationInfo(c.last.info, info) {
		candidate = c.last.candidate
	} else {
		capture, captureErr := controllerCaptureCandidate(resolved)
		err = captureErr
		if err != nil {
			c.last = nil
			return Decision{State: StateUnavailable, Reason: "capture installed candidate: " + err.Error()}
		}
		candidate, info = capture.evidence, capture.info
		if info != nil && candidate.Method == ImageMethodPathnameObserved && !controllerObservationMatchesEvidence(info, candidate) {
			c.last = nil
			return Decision{State: StateUnavailable, Reason: "installed candidate changed while capturing evidence"}
		}
		c.last = &controllerObservation{path: resolved, info: info, candidate: candidate}
	}
	if sameControllerContent(c.incumbent, candidate) || !VersionStrictlyNewer(c.incumbent.EmbeddedVersion, candidate.EmbeddedVersion) {
		return Decision{State: StateNone}
	}
	reason, held, err := controllerHeldAt(c.statePath, candidate, now)
	decision := Decision{State: StateReady, Reason: "strictly newer installed release is ready"}
	if err != nil {
		decision = Decision{State: StateUnavailable, Reason: err.Error()}
	} else if held {
		decision = Decision{State: StateHeld, Reason: reason}
	}
	decision.Candidate = candidate
	return decision
}

func sameControllerObservationInfo(first, second os.FileInfo) bool {
	left, leftOK := captureImageFileIdentity(first)
	right, rightOK := captureImageFileIdentity(second)
	return leftOK && rightOK && left == right && first.Size() == second.Size()
}

func controllerObservationMatchesEvidence(info os.FileInfo, evidence ImageEvidence) bool {
	identity, ok := captureImageFileIdentity(info)
	return ok && info.Size() == evidence.Size && identity.Device == evidence.Device && identity.Inode == evidence.Inode && identity.CTimeSec*1_000_000_000+identity.CTimeNsec == evidence.CTimeNS
}

func (c *Controller) readCandidate() (ImageEvidence, error) {
	resolved, err := resolveControllerLocator(c.locator)
	if err != nil {
		return ImageEvidence{}, err
	}
	capture, err := controllerCaptureCandidate(resolved)
	return capture.evidence, err
}

func sameControllerContent(first, second ImageEvidence) bool {
	return first.Platform == second.Platform && first.Size == second.Size && first.SHA256 == second.SHA256
}

func controllerHeldAt(path string, candidate ImageEvidence, now time.Time) (string, bool, error) {
	state, err := readControllerState(path)
	if err != nil {
		return "", false, err
	}
	return controllerHeld(state, candidate, now)
}

func controllerHeld(state controllerState, candidate ImageEvidence, now time.Time) (string, bool, error) {
	if err := validateControllerState(state); err != nil {
		return "", false, err
	}
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.IsFutureUncertain(now) {
			return "", false, errors.New("replacement attempt timestamp is uncertain")
		}
	}
	if RefusedCandidatesContain(state.RefusedCandidates, candidate) {
		return "candidate was already refused", true, nil
	}
	fresh := 0
	for _, attempt := range state.Attempts {
		if attempt.Status != AttemptStatusAttempt || !attempt.IsFresh(now) {
			continue
		}
		fresh++
		if attempt.Matches(candidate) {
			return attempt.RefusalReason(), true, nil
		}
	}
	if len(state.Attempts) == AttemptLimit && fresh == AttemptLimit {
		return "replacement attempt record holds eight fresh unresolved attempts", true, nil
	}
	return "", false, nil
}

// Arm switches eligible to armed under one state-locked eligibility/write
// critical section. One candidate is offered to the supervisor at a time.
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
	if off, reason := c.kill.Off(); off {
		return fmt.Errorf("self-upgrade is disabled: %s", reason)
	}
	state, err := readControllerState(c.statePath)
	if err != nil {
		return err
	}
	current, err := c.readCandidate()
	if err != nil {
		c.last = nil
		return err
	}
	// Ready decisions are advisory: Arm revalidates the supplied candidate
	// under the lock before writing, so a later Check cannot revive it.
	if RefusedCandidateFromEvidence(current) != RefusedCandidateFromEvidence(candidate) {
		c.last = nil
		return errors.New("installed candidate differs from the decision and armed candidate")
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
	armed := RefusedCandidateFromEvidence(candidate)
	state.Armed = &armed
	if err := writeControllerState(c.statePath, state); err != nil {
		return err
	}
	c.last = nil
	return nil
}

// Replace consumes only the single handoff set by Arm. Any return keeps its
// Attempt, disarming just the hand-off; inconclusive image swaps are never
// remembered as verification refusals.
func (c *Controller) Replace(now time.Time, argv, env []string) (returnErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	// A classified absent handoff must not turn an ordinary child exit into a
	// refresh failure; an unreadable or invalid record still fails closed.
	if c.statePath == "" || c.lockPath == "" {
		return errors.New(c.reason)
	}
	// No handoff is an ordinary exit, whatever is wrong with the incumbent.
	// Classify it read-only: an unarmed exit must not create state or a lock.
	state, err := readControllerState(c.statePath)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHandoffUnreadable, err)
	}
	if state.Armed == nil {
		return ErrNoArmedAttempt
	}
	release, err := lockControllerState(c.lockPath)
	if err != nil {
		return err
	}
	defer func() {
		if returnErr != nil {
			state, readErr := readControllerState(c.statePath)
			if readErr == nil && state.Armed != nil {
				state.Armed = nil
				returnErr = errors.Join(returnErr, writeControllerState(c.statePath, state))
			}
			returnErr = errors.Join(returnErr, readErr)
		}
		returnErr = errors.Join(returnErr, release.Close())
	}()
	state, err = readControllerState(c.statePath)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHandoffUnreadable, err)
	}
	if state.Armed == nil {
		return ErrNoArmedAttempt
	}
	if c.reason != "" {
		return errors.New(c.reason)
	}
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("self-upgrade argv is empty")
	}
	if off, reason := c.kill.Off(); off {
		return fmt.Errorf("self-upgrade is disabled: %s", reason)
	}
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.IsFutureUncertain(now) {
			return errors.New("replacement attempt timestamp is uncertain")
		}
	}
	match := false
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.IsFresh(now) && attempt.Candidate == *state.Armed {
			match = true
		}
	}
	if !match {
		return ErrNoArmedAttempt
	}
	candidate, err := c.readCandidate()
	if err != nil || RefusedCandidateFromEvidence(candidate) != *state.Armed {
		if err == nil {
			err = errors.New("installed locator holds a different image")
		}
		return fmt.Errorf("installed locator no longer holds an armed image: %w", err)
	}
	if RefusedCandidatesContain(state.RefusedCandidates, candidate) {
		state.Armed = nil
		return errors.Join(errors.New("self-upgrade candidate was already refused"), writeControllerState(c.statePath, state))
	}
	if sameControllerContent(c.incumbent, candidate) || !VersionStrictlyNewer(c.incumbent.EmbeddedVersion, candidate.EmbeddedVersion) {
		state.Armed = nil
		return errors.Join(ErrNoArmedAttempt, writeControllerState(c.statePath, state))
	}
	armed := *state.Armed
	evidence := ImageEvidence{Platform: armed.Platform, Device: armed.Device, Inode: armed.Inode, Size: armed.Size, SHA256: armed.SHA256, EmbeddedVersion: armed.EmbeddedVersion}
	state.Armed = nil
	if err := writeControllerState(c.statePath, state); err != nil {
		return err
	}
	if err := controllerExecImage(candidate, argv, WithInstalledImage(env, c.locator)); err != nil {
		if !inconclusiveControllerError(err) {
			current, readErr := readControllerState(c.statePath)
			var writeErr error
			if readErr == nil {
				current.RefusedCandidates = RememberRefusal(current.RefusedCandidates, evidence)
				writeErr = writeControllerState(c.statePath, current)
			}
			return errors.Join(err, readErr, writeErr)
		}
		return err
	}
	return nil
}

func inconclusiveControllerError(err error) bool {
	return errors.Is(err, ErrImageChangedWhileHashing) || strings.Contains(err.Error(), "candidate changed while binding")
}

// Settle marks every attempt matching the captured running image, never a
// locator. Invalid or fresh-start configurations do not create state.
func (c *Controller) Settle(now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason != "" || c.incumbent.SHA256 == "" || c.statePath == "" {
		return nil
	}
	if _, err := os.Lstat(c.statePath); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	release, err := lockControllerState(c.lockPath)
	if err != nil {
		return err
	}
	defer func() { _ = release.Close() }()
	state, err := readControllerState(c.statePath)
	if err != nil {
		return err
	}
	changed := false
	for _, attempt := range state.Attempts {
		if attempt.Status == AttemptStatusAttempt && attempt.IsFutureUncertain(now) {
			return errors.New("replacement attempt timestamp is uncertain")
		}
	}
	for index := range state.Attempts {
		attempt := &state.Attempts[index]
		if attempt.Status != AttemptStatusAttempt || !attempt.SameImage(c.incumbent) {
			continue
		}
		attempt.Status = AttemptStatusSettled
		if state.Armed != nil && *state.Armed == attempt.Candidate {
			state.Armed = nil
		}
		changed = true
	}
	if !changed {
		return nil
	}
	if err := writeControllerState(c.statePath, state); err != nil {
		return err
	}
	c.last = nil
	return nil
}

// SetWaitingOn records live-work detail supplied by owner's quiet probe.
func (c *Controller) SetWaitingOn(what string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waiting = what
}

func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	off, reason := c.kill.Off()
	status := Status{Enabled: !off, State: c.decision.State, Reason: c.decision.Reason, RunningVersion: c.runningVersion, WaitingOn: c.waiting}
	if c.decision.State != StateNone && c.decision.State != "" {
		status.CandidateVersion = c.decision.Candidate.EmbeddedVersion
	}
	if off {
		status.State, status.DisabledReason, status.Reason = StateDisabled, reason, reason
	} else if c.reason != "" {
		status.State, status.Reason = StateUnavailable, c.reason
	} else if !off && status.State == "" {
		status.State = StateNone
	}
	status.Eligible = !off && c.reason == "" && status.State != StateUnavailable
	return status
}

type controllerState struct {
	Schema            int                `json:"schema"`
	RefusedCandidates []RefusedCandidate `json:"refused_candidates,omitempty"`
	Attempts          []Attempt          `json:"attempts,omitempty"`
	Armed             *RefusedCandidate  `json:"armed,omitempty"`
}

func readControllerState(path string) (controllerState, error) {
	file, err := openControllerStateFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return controllerState{Schema: 1}, nil
	}
	if err != nil {
		return controllerState{}, err
	}
	if file == nil {
		return controllerState{}, errors.New("self-upgrade state file unavailable")
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return controllerState{}, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() < 0 || info.Size() > 64*1024 {
		return controllerState{}, errors.New("self-upgrade state is not a bounded private regular file")
	}
	if err := ownedfile.ValidatePathOwnership("self-upgrade state", path, info); err != nil {
		return controllerState{}, err
	}
	var state controllerState
	decoder := json.NewDecoder(io.LimitReader(file, 64*1024+1))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return controllerState{}, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return controllerState{}, errors.New("self-upgrade state has trailing data")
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
	for index, candidate := range state.RefusedCandidates {
		if err := validateControllerCandidate(candidate); err != nil {
			return err
		}
		for _, other := range state.RefusedCandidates[:index] {
			if candidate == other {
				return errors.New("self-upgrade refusals contain a duplicate candidate")
			}
		}
	}
	if state.Armed != nil {
		if err := validateControllerCandidate(*state.Armed); err != nil {
			return err
		}
		match := false
		for _, attempt := range state.Attempts {
			if attempt.Status == AttemptStatusAttempt && attempt.Candidate == *state.Armed {
				match = true
			}
		}
		if !match {
			return errors.New("self-upgrade hand-off has no unsettled matching attempt")
		}
	}
	return ValidateAttempts(state.Attempts)
}

func validateControllerCandidate(candidate RefusedCandidate) error {
	if candidate.Platform != runtime.GOOS || candidate.Device == 0 || candidate.Inode == 0 || candidate.Size <= 0 || !ValidSHA256(candidate.SHA256) ||
		strings.TrimSpace(candidate.EmbeddedVersion) == "" || strings.TrimSpace(candidate.EmbeddedVersion) != candidate.EmbeddedVersion || strings.ContainsRune(candidate.EmbeddedVersion, 0) {
		return errors.New("self-upgrade refusal identity is invalid")
	}
	return nil
}

func writeControllerState(path string, state controllerState) error {
	state.Schema = 1
	if err := validateControllerState(state); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if len(raw) > 64*1024 {
		return errors.New("self-upgrade state exceeds its bound")
	}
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
