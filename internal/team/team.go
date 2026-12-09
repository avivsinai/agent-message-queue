// Package team owns the amq-team companion's team records and lifecycle.
package team

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const (
	SchemaVersion = 1
	maxNameBytes  = 40
	layerDir      = "extensions/amq-team"
	teamsDir      = layerDir + "/teams"
)

type CoderSpec struct {
	Program string
	Model   string
}

type Spec struct {
	Root   string
	Repo   string
	Name   string
	Coders []CoderSpec
}

type Seat struct {
	Handle   string `json:"handle"`
	Program  string `json:"program"`
	Model    string `json:"model,omitempty"`
	Worktree string `json:"worktree"`
}

type Record struct {
	Schema        int    `json:"schema"`
	Name          string `json:"name"`
	Repo          string `json:"repo"`
	Session       string `json:"session"`
	State         string `json:"state"`
	SubjectDigest string `json:"subject_digest,omitempty"`
	Lead          Seat   `json:"lead"`
	Coders        []Seat `json:"coders"`
	CreatedUTC    string `json:"created_utc"`
	ClosedUTC     string `json:"closed_utc,omitempty"`
}

type Result struct {
	Record   Record                `json:"record"`
	Commands []launchapi.CommandV1 `json:"commands,omitempty"`
}

type SkippedRecord struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

type ListResult struct {
	Teams   []Record        `json:"teams"`
	Skipped []SkippedRecord `json:"skipped"`
}

type Dependencies struct {
	Git     gitRunner
	AMQPath string
}

func DefaultDependencies() Dependencies { return Dependencies{Git: runGit} }

func (d Dependencies) withDefaults() Dependencies {
	if d.Git == nil {
		d.Git = runGit
	}
	return d
}

func openQueueRoot(path string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}

func openBaseRoot(path string) (*fsq.DeliveryRoot, error) {
	base, known := (route.Walker{}).ClassifyRootWithEvidence(path)
	if !known {
		return nil, fmt.Errorf("unknown AMQ base root %s", path)
	}
	if base != "" {
		return nil, fmt.Errorf("root must be a base root, not session root %s", base)
	}
	return openQueueRoot(path)
}

func Create(ctx context.Context, deps Dependencies, spec Spec) (result Result, returnErr error) {
	deps = deps.withDefaults()
	if err := fsq.ValidateHandle(spec.Name); err != nil {
		return Result{}, fmt.Errorf("invalid team name: %w", err)
	}
	if len(spec.Name) > maxNameBytes {
		return Result{}, fmt.Errorf("team name exceeds %d bytes", maxNameBytes)
	}
	repo, ref, err := repoFacts(ctx, deps.Git, spec.Repo)
	if err != nil {
		return Result{}, err
	}
	root, err := openBaseRoot(spec.Root)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadRegularNoFollow("meta/config.json"); err != nil {
		return Result{}, fmt.Errorf("team root is not initialized: %w", err)
	}
	if _, err := root.Stat(spec.Name); err == nil {
		return Result{}, fmt.Errorf("name %s already exists under the base root", spec.Name)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Result{}, err
	}

	record := Record{Schema: SchemaVersion, Name: spec.Name, Repo: repo, Session: spec.Name, State: "starting",
		Lead: Seat{Handle: spec.Name + "-lead", Program: "claude", Worktree: repo}, Coders: make([]Seat, 0, len(spec.Coders)),
		CreatedUTC: time.Now().UTC().Format(time.RFC3339)}
	for i, coder := range spec.Coders {
		if coder.Program == "" || coder.Model == "" {
			return Result{}, errors.New("each coder requires a program and model")
		}
		record.Coders = append(record.Coders, Seat{Handle: fmt.Sprintf("%s-%d", spec.Name, i+1), Program: coder.Program,
			Model: coder.Model, Worktree: filepath.Join(repo, ".worktrees", fmt.Sprintf("%s-%d", spec.Name, i+1))})
	}
	if err := writeManifest(root); err != nil {
		return Result{}, err
	}

	var madeWorktrees []string
	var recordWritten, applyAttempted, succeeded bool
	handles := []string{record.Lead.Handle}
	for _, coder := range record.Coders {
		handles = append(handles, coder.Handle)
	}
	defer func() {
		if succeeded || !recordWritten {
			return
		}
		cleanupErr := rollbackCreate(ctx, deps.Git, root, record, madeWorktrees, applyAttempted, handles)
		returnErr = errors.Join(returnErr, cleanupErr)
	}()

	lockPath := filepath.Join(root.Base(), layerDir, "lifecycle.lock")
	err = lock.WithExclusiveFileLock(lockPath, func() error {
		listing, err := ReadAll(root.Base())
		if err != nil {
			return err
		}
		for _, skipped := range listing.Skipped {
			if skipped.Name == spec.Name+".json" {
				return fmt.Errorf("team record %s is unreadable; repair or remove it before new", skipped.Name)
			}
		}
		for _, other := range listing.Teams {
			if other.Name == spec.Name {
				return fmt.Errorf("team %s already exists in state %s", spec.Name, other.State)
			}
			if filepath.Clean(other.Repo) == repo && other.State != "closed" {
				record.Lead.Worktree = filepath.Join(repo, ".worktrees", spec.Name+"-lead")
			}
		}
		request, err := prepareRequest(record, root.Base(), deps.AMQPath)
		if err != nil {
			return err
		}
		if err := writeRecord(root, record); err != nil {
			return err
		}
		recordWritten = true
		if record.Lead.Worktree != repo {
			if err := ensureWorktree(ctx, deps.Git, repo, record.Lead.Worktree, ref); err != nil {
				return err
			}
			madeWorktrees = append(madeWorktrees, record.Lead.Worktree)
		}
		for _, coder := range record.Coders {
			if err := ensureWorktree(ctx, deps.Git, repo, coder.Worktree, ref); err != nil {
				return err
			}
			madeWorktrees = append(madeWorktrees, coder.Worktree)
		}
		prepared, err := launchapi.Prepare(ctx, request)
		if err != nil {
			return err
		}
		for _, observation := range prepared.Observations {
			if observation.ReasonCode != "" {
				return fmt.Errorf("launch seat %s is unsupported: %s", observation.Handle, observation.ReasonCode)
			}
		}
		if prepared.Outcome == launchapi.PrepareOutcomeUnsupported {
			return fmt.Errorf("launch is unsupported: %s", prepared.Reason)
		}
		var decisions []launchapi.DecisionV1
		for _, action := range prepared.RequiredActions {
			if action.Kind != launchapi.RequiredActionTrustConfirmation {
				return fmt.Errorf("launch requires action %s: %s", action.ReasonCode, action.Detail)
			}
			decisions = append(decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionTrustExactSubject})
		}
		applyAttempted = true
		applied, err := launchapi.Apply(ctx, launchapi.ApplyRequestV1{RequestVersion: launchapi.RequestVersionV1, Prepare: request,
			SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisions})
		if err != nil {
			return err
		}
		if applied.ReasonCode != "commands_emitted" || len(applied.Commands) != len(handles) || strings.TrimSpace(applied.SubjectDigest) == "" {
			return launchApplyError(applied)
		}
		record.State, record.SubjectDigest = "open", applied.SubjectDigest
		if err := writeRecord(root, record); err != nil {
			return err
		}
		result = Result{Record: record, Commands: applied.Commands}
		succeeded = true
		return nil
	})
	return result, err
}

func launchApplyError(applied launchapi.ApplyResultV1) error {
	details := []string{applied.Outcome, applied.ReasonCode, applied.FailureDetail}
	for _, observation := range applied.Observations {
		if observation.ReasonCode != "" {
			details = append(details, observation.Handle+":"+observation.ReasonCode)
		}
		if observation.Execution != "" && observation.Execution != "none" {
			details = append(details, observation.Handle+":execution="+observation.Execution)
		}
		if observation.Resource != "" && observation.Resource != "none" {
			details = append(details, observation.Handle+":resource="+observation.Resource)
		}
	}
	return fmt.Errorf("launch did not emit every seat command: %s", strings.Join(details, "; "))
}

func rollbackCreate(ctx context.Context, git gitRunner, root *fsq.DeliveryRoot, record Record, worktrees []string, applyAttempted bool, handles []string) error {
	var errs []error
	for i := len(worktrees) - 1; i >= 0; i-- {
		if _, err := os.Stat(worktrees[i]); err == nil {
			if _, err := gitOutput(ctx, git, "-C", record.Repo, "worktree", "remove", worktrees[i]); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if applyAttempted {
		if err := removeCreatedSession(filepath.Join(root.Base(), record.Session), handles); err != nil {
			errs = append(errs, err)
		}
	}
	if err := root.Remove(filepath.Join(teamsDir, record.Name+".json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func removeCreatedSession(path string, handles []string) error {
	root, err := openQueueRoot(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect new session during rollback: %w", err)
	}
	data, readErr := root.ReadRegularNoFollow("meta/config.json")
	_ = root.Close()
	if readErr != nil {
		return fmt.Errorf("preserve session with unreadable roster during rollback: %w", readErr)
	}
	var cfg struct {
		Agents []string `json:"agents"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("preserve session with invalid roster during rollback: %w", err)
	}
	slices.Sort(cfg.Agents)
	want := slices.Clone(handles)
	slices.Sort(want)
	if !slices.Equal(cfg.Agents, want) {
		return errors.New("preserve session whose roster differs from this create call")
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("preserve uncertain session directory during rollback")
	}
	// The preflight proved this name absent. The exact roster check prevents
	// rollback from deleting a pre-existing or independently adopted session.
	return os.RemoveAll(path)
}

func prepareRequest(record Record, root, amqPath string) (launchapi.PrepareRequestV1, error) {
	if amqPath == "" {
		path, err := defaultAMQPath()
		if err != nil {
			return launchapi.PrepareRequestV1{}, err
		}
		amqPath = path
	}
	request := launchapi.PrepareRequestV1{RequestVersion: launchapi.RequestVersionV1, Launcher: "commands", AMQExecutable: amqPath,
		Target: launchapi.TargetV1{ProjectRoot: record.Repo, SessionRoot: filepath.Join(root, record.Session), Session: record.Session},
		Intent: launchapi.LaunchIntentV1{IntentVersion: launchapi.IntentVersionV1}}
	for _, seat := range append([]Seat{record.Lead}, record.Coders...) {
		args := []string(nil)
		if seat.Model != "" {
			args = []string{"--model", seat.Model}
		}
		request.Intent.Participants = append(request.Intent.Participants, launchapi.ParticipantV1{
			Handle: seat.Handle, Runnable: true, Executable: seat.Program, Args: args, ResumePolicy: launchapi.ResumePolicyFresh,
			Cwd:       &launchapi.WorkingDirectoryV1{Kind: launchapi.WorkingDirectoryAbsolute, Path: seat.Worktree},
			Execution: &launchapi.ExecutionOptionsV1{Wake: launchapi.WakeOptionsV1{Mode: launchapi.WakeEnabled}},
		})
	}
	return request, request.Validate()
}

func defaultAMQPath() (string, error) {
	if current, err := os.Executable(); err == nil {
		sibling := filepath.Join(filepath.Dir(current), "amq")
		if info, err := os.Stat(sibling); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return sibling, nil
		}
	}
	path, err := exec.LookPath("amq")
	if err != nil {
		return "", fmt.Errorf("resolve amq executable: %w", err)
	}
	return path, nil
}

func List(rootPath string) ([]Record, error) {
	listing, err := ReadAll(rootPath)
	return listing.Teams, err
}

func ReadAll(rootPath string) (ListResult, error) {
	listing := ListResult{Teams: []Record{}, Skipped: []SkippedRecord{}}
	root, err := openBaseRoot(rootPath)
	if err != nil {
		return listing, err
	}
	defer func() { _ = root.Close() }()
	entries, err := root.ReadDir(teamsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return listing, nil
	}
	if err != nil {
		return listing, err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := root.ReadRegularNoFollow(filepath.Join(teamsDir, entry.Name()))
		if err == nil {
			var record Record
			record, err = decodeRecord(data)
			if err == nil {
				listing.Teams = append(listing.Teams, record)
				continue
			}
		}
		listing.Skipped = append(listing.Skipped, SkippedRecord{Name: entry.Name(), Reason: err.Error()})
	}
	slices.SortFunc(listing.Teams, func(a, b Record) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(listing.Skipped, func(a, b SkippedRecord) int { return strings.Compare(a.Name, b.Name) })
	return listing, nil
}

func decodeRecord(data []byte) (Record, error) {
	var record Record
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&record); err != nil {
		return record, err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return record, errors.New("trailing JSON")
	}
	return record, record.validate()
}

func (record Record) validate() error {
	if record.Schema != SchemaVersion {
		return fmt.Errorf("unsupported schema %d", record.Schema)
	}
	if err := fsq.ValidateHandle(record.Name); err != nil {
		return err
	}
	if record.Session != record.Name || (record.State != "starting" && record.State != "open" && record.State != "closed") {
		return errors.New("invalid team identity or state")
	}
	for i, seat := range append([]Seat{record.Lead}, record.Coders...) {
		want := fmt.Sprintf("%s-%d", record.Name, i)
		if i == 0 {
			want = record.Name + "-lead"
		}
		if seat.Handle != want || seat.Program == "" || !filepath.IsAbs(seat.Worktree) || (i > 0 && seat.Model == "") {
			return fmt.Errorf("invalid seat %d", i)
		}
	}
	if !filepath.IsAbs(record.Repo) {
		return errors.New("repo is not absolute")
	}
	return nil
}

func writeRecord(root *fsq.DeliveryRoot, record Record) error {
	if err := record.validate(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(teamsDir, record.Name+".json", append(data, '\n'), 0o600)
	return err
}

func writeManifest(root *fsq.DeliveryRoot) error {
	manifest := map[string]any{"schema_version": 1, "layer": "amq-team", "version": "1", "owns": []string{teamsDir + "/*.json"}}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(layerDir, "manifest.json", append(data, '\n'), 0o600)
	return err
}

func runGit(ctx context.Context, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, "git", args...).CombinedOutput()
	return string(output), err
}
