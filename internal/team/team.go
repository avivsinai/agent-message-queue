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
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/config"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

const (
	SchemaVersion = 1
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

type Dependencies struct {
	CreateSession func(context.Context, string, string, []string) error
	Prepare       func(context.Context, launchapi.PrepareRequestV1) (launchapi.PrepareResultV1, error)
	Apply         func(context.Context, launchapi.ApplyRequestV1) (launchapi.ApplyResultV1, error)
	Git           gitRunner
	AMQPath       string
}

func DefaultDependencies() Dependencies {
	return Dependencies{CreateSession: createSession, Prepare: launchapi.Prepare, Apply: launchapi.Apply, Git: runGit}
}

func (d Dependencies) withDefaults() Dependencies {
	if d.CreateSession == nil {
		d.CreateSession = createSession
	}
	if d.Prepare == nil {
		d.Prepare = launchapi.Prepare
	}
	if d.Apply == nil {
		d.Apply = launchapi.Apply
	}
	if d.Git == nil {
		d.Git = runGit
	}
	return d
}

func openRoot(path string) (*fsq.DeliveryRoot, error) {
	identity, err := fsq.SnapshotDeliveryRoot(path)
	if err != nil {
		return nil, err
	}
	return fsq.OpenDeliveryRoot(path, identity)
}

func Create(ctx context.Context, deps Dependencies, spec Spec) (Result, error) {
	deps = deps.withDefaults()
	if err := fsq.ValidateHandle(spec.Name); err != nil {
		return Result{}, fmt.Errorf("invalid team name: %w", err)
	}
	repo, ref, err := repoFacts(ctx, deps.Git, spec.Repo)
	if err != nil {
		return Result{}, err
	}
	root, err := openRoot(spec.Root)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = root.Close() }()
	if _, err := root.ReadRegularNoFollow("meta/config.json"); err != nil {
		return Result{}, fmt.Errorf("team root is not initialized: %w", err)
	}

	record := Record{Schema: SchemaVersion, Name: spec.Name, Repo: repo, Session: spec.Name, State: "starting",
		Lead: Seat{Handle: spec.Name + "-lead", Program: "claude", Worktree: repo}, CreatedUTC: time.Now().UTC().Format(time.RFC3339)}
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
	lockPath := filepath.Join(root.Base(), layerDir, "lifecycle.lock")
	var result Result
	err = lock.WithExclusiveFileLock(lockPath, func() error {
		existing, err := List(root.Base())
		if err != nil {
			return err
		}
		for _, other := range existing {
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
		if record.Lead.Worktree != repo {
			if err := ensureWorktree(ctx, deps.Git, repo, record.Lead.Worktree, ref); err != nil {
				return err
			}
		}
		for _, coder := range record.Coders {
			if err := ensureWorktree(ctx, deps.Git, repo, coder.Worktree, ref); err != nil {
				return err
			}
		}
		handles := []string{record.Lead.Handle}
		for _, coder := range record.Coders {
			handles = append(handles, coder.Handle)
		}
		if err := deps.CreateSession(ctx, spec.Root, record.Session, handles); err != nil {
			return err
		}
		prepared, err := deps.Prepare(ctx, request)
		if err != nil {
			return err
		}
		var decisions []launchapi.DecisionV1
		for _, action := range prepared.RequiredActions {
			if action.Kind != launchapi.RequiredActionTrustConfirmation {
				return fmt.Errorf("launch requires action %s: %s", action.ReasonCode, action.Detail)
			}
			decisions = append(decisions, launchapi.DecisionV1{ActionID: action.ActionID, Choice: launchapi.DecisionTrustExactSubject})
		}
		applied, err := deps.Apply(ctx, launchapi.ApplyRequestV1{RequestVersion: launchapi.RequestVersionV1, Prepare: request,
			SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisions})
		if err != nil {
			return err
		}
		if len(applied.Commands) != len(handles) || strings.TrimSpace(applied.SubjectDigest) == "" {
			return fmt.Errorf("launch did not emit one command per seat: %s", applied.ReasonCode)
		}
		record.State, record.SubjectDigest = "open", applied.SubjectDigest
		if err := writeRecord(root, record); err != nil {
			return err
		}
		result = Result{Record: record, Commands: applied.Commands}
		return nil
	})
	return result, err
}

func prepareRequest(record Record, root, amqPath string) (launchapi.PrepareRequestV1, error) {
	if amqPath == "" {
		path, err := exec.LookPath("amq")
		if err != nil {
			return launchapi.PrepareRequestV1{}, fmt.Errorf("resolve amq executable: %w", err)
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

func List(rootPath string) ([]Record, error) {
	root, err := openRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	entries, err := root.ReadDir(teamsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return []Record{}, nil
	}
	if err != nil {
		return nil, err
	}
	var records []Record
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := root.ReadRegularNoFollow(filepath.Join(teamsDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		record, err := decodeRecord(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
		records = append(records, record)
	}
	slices.SortFunc(records, func(a, b Record) int { return strings.Compare(a.Name, b.Name) })
	return records, nil
}

func decodeRecord(data []byte) (Record, error) {
	var record Record
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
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
	manifest := map[string]any{"schema_version": 1, "layer": "amq-team", "version": "1", "owns": []string{"teams/*.json"}}
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	_, err = root.WriteFileAtomic(layerDir, "manifest.json", append(data, '\n'), 0o600)
	return err
}

func createSession(_ context.Context, rootPath, name string, handles []string) error {
	root, err := openRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	child, err := root.PublishInitializedDirectChildExclusive(name, 0o700, func(child *fsq.DeliveryRoot) error {
		if err := child.EnsureRootDirs(); err != nil {
			return err
		}
		for _, handle := range append(slices.Clone(handles), "user") {
			if err := child.EnsureAgentDirs(handle); err != nil {
				return err
			}
		}
		return config.WriteConfigOn(child, config.Config{Version: format.CurrentVersion,
			CreatedUTC: time.Now().UTC().Format(time.RFC3339), Agents: handles}, false)
	})
	if err != nil {
		return fmt.Errorf("create team session: %w", err)
	}
	return child.Close()
}

func runGit(ctx context.Context, args ...string) (string, error) {
	output, err := exec.CommandContext(ctx, "git", args...).CombinedOutput()
	return string(output), err
}
