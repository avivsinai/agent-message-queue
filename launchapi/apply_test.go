package launchapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

func TestPrepareApplyCreatesAuthorizedProfileBaseRoot(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	projectRoot, err := filepath.EvalSymlinks(fixture.request.Target.ProjectRoot)
	if err != nil {
		t.Fatal(err)
	}
	fixture.request.Target.ProjectRoot = projectRoot
	configuredPath := filepath.Join(fixture.root, "configured-mail")
	if err := os.Mkdir(configuredPath, 0o700); err != nil {
		t.Fatal(err)
	}
	configuredRoot, err := filepath.EvalSymlinks(configuredPath)
	if err != nil {
		t.Fatal(err)
	}
	profileRoot := filepath.Join(configuredRoot, "profile-a")
	sessionRoot := filepath.Join(profileRoot, "collab")
	amqrc, err := json.Marshal(map[string]string{"root": configuredRoot})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.request.Target.ProjectRoot, ".amqrc"), append(amqrc, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.request.Target.BaseRoot = profileRoot
	fixture.request.Target.SessionRoot = sessionRoot
	fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
	before := snapshotTestTree(t, fixture.root)

	prepared, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	if after := snapshotTestTree(t, fixture.root); after != before {
		t.Fatalf("Prepare changed filesystem: before=%s after=%s", before, after)
	}
	if prepared.Outcome != PrepareOutcomeReady || len(prepared.RequiredActions) != 0 {
		t.Fatalf("Prepare result = %#v", prepared)
	}
	if len(prepared.PlannedWrites) != 1 || prepared.PlannedWrites[0].Kind != PlannedWriteCreateBaseRoot || prepared.PlannedWrites[0].Path != profileRoot {
		t.Fatalf("planned writes = %#v", prepared.PlannedWrites)
	}

	applied, err := Apply(context.Background(), ApplyRequestV1{
		RequestVersion: RequestVersionV1,
		Prepare:        fixture.request,
		SubjectSchema:  prepared.SubjectSchema,
		SubjectDigest:  prepared.SubjectDigest,
		Decisions:      []DecisionV1{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if applied.Outcome != "provisioned_no_runnable" {
		t.Fatalf("Apply result = %#v", applied)
	}
	for _, path := range []string{profileRoot, sessionRoot, filepath.Join(sessionRoot, "agents", "operator")} {
		info, err := os.Stat(path)
		if err != nil || !info.IsDir() {
			t.Fatalf("created path %s: info=%v err=%v", path, info, err)
		}
		if path != filepath.Join(sessionRoot, "agents", "operator") && info.Mode().Perm() != 0o700 {
			t.Fatalf("created path %s mode = %o, want 0700", path, info.Mode().Perm())
		}
	}
}

func TestApplyDeclaredFactCompatibilityAndRefusal(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fact  string
		valid bool
		want  string
	}{
		{name: "absent fact keeps legacy apply"},
		{name: "valid declared fact refuses apply", valid: true, want: "declared team record"},
		{name: "corrupt fact fails closed", fact: "{", want: "declared fact invalid"},
		{name: "wrong version fails closed", fact: `{"version":2,"team":"collab"}`, want: "declared fact invalid"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newPublicPrepareFixture(t, true)
			fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
			prepared, err := Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			if tt.valid {
				identity, err := fsq.SnapshotDeliveryRoot(fixture.request.Target.SessionRoot)
				if err != nil {
					t.Fatal(err)
				}
				root, err := fsq.OpenDeliveryRoot(fixture.request.Target.SessionRoot, identity)
				if err != nil {
					t.Fatal(err)
				}
				lease, err := internallaunch.AcquireDeclarationLease(root, "")
				if err != nil {
					t.Fatal(err)
				}
				if err := internallaunch.WriteDeclaredFact(root, lease, "collab"); err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				if err := root.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if tt.fact != "" {
				path := filepath.Join(fixture.request.Target.SessionRoot, internallaunch.DeclaredFactPath)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tt.fact), 0o600); err != nil {
					t.Fatal(err)
				}
				identity, err := fsq.SnapshotDeliveryRoot(fixture.request.Target.SessionRoot)
				if err != nil {
					t.Fatal(err)
				}
				root, err := fsq.OpenDeliveryRoot(fixture.request.Target.SessionRoot, identity)
				if err != nil {
					t.Fatal(err)
				}
				lease, err := internallaunch.AcquireDeclarationLease(root, "")
				if err != nil {
					t.Fatal(err)
				}
				if err := lease.Release(); err != nil {
					t.Fatal(err)
				}
				if err := root.Close(); err != nil {
					t.Fatal(err)
				}
			}
			var beforeLaunchDir os.FileInfo
			if tt.want != "" {
				beforeLaunchDir, err = os.Stat(filepath.Join(fixture.request.Target.SessionRoot, "meta", "launch"))
				if err != nil {
					t.Fatal(err)
				}
			}
			before := snapshotTestTree(t, fixture.request.Target.SessionRoot)
			result, err := Apply(context.Background(), ApplyRequestV1{
				RequestVersion: RequestVersionV1,
				Prepare:        fixture.request,
				SubjectSchema:  prepared.SubjectSchema,
				SubjectDigest:  prepared.SubjectDigest,
				Decisions:      []DecisionV1{},
			})
			if tt.want == "" {
				if err != nil || result.Outcome != "provisioned_no_runnable" {
					t.Fatalf("legacy Apply result = %#v, %v", result, err)
				}
				return
			}
			if err != nil || result.Outcome != "action_required" || result.ReasonCode != "launch_lease_unavailable" {
				t.Fatalf("Apply result = %#v, error = %v, want lease refusal (%s)", result, err, tt.want)
			}
			if after := snapshotTestTree(t, fixture.request.Target.SessionRoot); after != before {
				t.Fatalf("refused Apply changed the session:\nbefore=%s\nafter=%s", before, after)
			}
			afterLaunchDir, statErr := os.Stat(filepath.Join(fixture.request.Target.SessionRoot, "meta", "launch"))
			if statErr != nil {
				t.Fatal(statErr)
			}
			if !afterLaunchDir.ModTime().Equal(beforeLaunchDir.ModTime()) {
				t.Fatalf("refused Apply rewrote the launch lease: before=%v after=%v", beforeLaunchDir.ModTime(), afterLaunchDir.ModTime())
			}
		})
	}
}

func TestApplyWithPreflightRunsBeforeSessionPublication(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
	prepared, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	refusal := errors.New("public preflight refused")
	calls := 0
	_, err = ApplyWithPreflight(context.Background(), ApplyRequestV1{
		RequestVersion: RequestVersionV1,
		Prepare:        fixture.request,
		SubjectSchema:  prepared.SubjectSchema,
		SubjectDigest:  prepared.SubjectDigest,
		Decisions:      []DecisionV1{},
	}, func() error {
		calls++
		return refusal
	})
	if !errors.Is(err, refusal) || calls != 1 {
		t.Fatalf("public preflight calls = %d, error = %v", calls, err)
	}
	if _, err := os.Stat(fixture.request.Target.SessionRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("public preflight published the session: %v", err)
	}
}

// Pre-prepare structural decode failures produce typed refusals, not bare
// EOF, truncated JSON or unknown-field errors. Both persisted launch states
// use the same public early-result shape.
func TestApplyUnreadableStateIsSchemaValidEarlyRefusal(t *testing.T) {
	for _, test := range []struct {
		name     string
		filename string
		input    string
		reason   string
	}{
		{name: "malformed binding", filename: "binding.json", input: "{not json\n", reason: "launch_binding_unreadable"},
		{name: "truncated binding", filename: "binding.json", input: "{\n", reason: "launch_binding_unreadable"},
		{name: "empty binding", filename: "binding.json", input: "", reason: "launch_binding_unreadable"},
		{name: "unknown binding field", filename: "binding.json", input: "{\"unknown\":true}", reason: "launch_binding_unreadable"},
		{name: "malformed journal", filename: "journal.json", input: "{not json\n", reason: "launch_journal_unreadable"},
	} {
		t.Run(fmt.Sprintf("%s input %q", test.filename, test.input), func(t *testing.T) {
			fixture := newPublicPrepareFixture(t, true)
			fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
			prepared, err := Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			request := ApplyRequestV1{RequestVersion: RequestVersionV1, Prepare: fixture.request, SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []DecisionV1{}}
			first, err := Apply(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			validateApplyResultSchema(t, first)
			path := filepath.Join(fixture.request.Target.SessionRoot, "meta", "launch", test.filename)
			if err := os.WriteFile(path, []byte(test.input), 0o600); err != nil {
				t.Fatal(err)
			}
			result, err := Apply(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			if result.ReasonCode != test.reason || result.Disposition != MutationDispositionNotAppliedV1 || result.SubjectSchema != SubjectSchemaV2 {
				t.Fatalf("malformed binding Apply = %#v", result)
			}
			for _, identity := range [...]string{result.SubjectDigest, result.PlanDigest, result.TrustDigest, result.SemanticDigest, result.Backend} {
				if identity != "" {
					t.Fatalf("early refusal contains never-prepared identity: %#v", result)
				}
			}
			for name, values := range map[string][]string{"desired": result.Roster.Desired, "present": result.Roster.Present, "missing": result.Roster.Missing, "extra": result.Roster.Extra} {
				if values == nil || len(values) != 0 {
					t.Fatalf("early refusal roster %s = %#v, want []", name, values)
				}
			}
			validateApplyResultSchema(t, result)
		})
	}
}

func TestApplyRecoveryFlagChangeRefusesSubjectChange(t *testing.T) {
	for _, tc := range []struct {
		name              string
		prepared, applied bool
	}{
		{name: "true stays true", prepared: true, applied: true},
		{name: "true then false refuses", prepared: true, applied: false},
		{name: "false then true refuses", prepared: false, applied: true},
		{name: "false stays false", prepared: false, applied: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newPublicPrepareFixture(t, false)
			fixture.request.RecoverExitedSeats = tc.prepared
			prepared, err := Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			paths := func() map[string]bool {
				out := map[string]bool{}
				_ = filepath.WalkDir(fixture.root, func(path string, entry fs.DirEntry, err error) error {
					if err == nil && entry.Type().IsRegular() {
						out[path] = true
					}
					return err
				})
				return out
			}
			before := paths()
			fixture.request.RecoverExitedSeats = tc.applied
			result, err := Apply(context.Background(), ApplyRequestV1{
				RequestVersion: RequestVersionV1, Prepare: fixture.request,
				SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest,
				Decisions: decisionsForPreparedActions(prepared),
			})
			if err != nil {
				t.Fatal(err)
			}
			if tc.prepared != tc.applied {
				if result.ReasonCode != "subject_changed" {
					t.Fatalf("changed recovery flag result = %#v", result)
				}
				for path := range paths() {
					if !before[path] && filepath.Ext(path) != ".lock" {
						t.Fatalf("changed recovery flag wrote execution state at %s", path)
					}
				}
				return
			}
			if result.ReasonCode != "commands_emitted" || result.PlanDigest != prepared.PlanDigest {
				t.Fatalf("unchanged recovery flag result = %#v", result)
			}
		})
	}
}

// #1159: an embedder of launchapi is not amq, so managed panes must run the
// AMQ executable the request names instead of the embedding binary.
func TestApplyRunsTheRequestedAMQExecutable(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	prepareWith := func(name string) (string, PrepareResultV1) {
		t.Helper()
		amq := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(amq, []byte(name), 0o700); err != nil {
			t.Fatal(err)
		}
		amq, err := filepath.EvalSymlinks(amq)
		if err != nil {
			t.Fatal(err)
		}
		fixture.request.AMQExecutable = amq
		prepared, err := Prepare(context.Background(), fixture.request)
		if err != nil {
			t.Fatal(err)
		}
		return amq, prepared
	}
	_, other := prepareWith("other-amq")
	amq, prepared := prepareWith("amq")
	if prepared.SubjectDigest == other.SubjectDigest {
		t.Fatalf("amq_executable did not enter the subject digest: %s", prepared.SubjectDigest)
	}
	result, err := Apply(context.Background(), ApplyRequestV1{
		RequestVersion: RequestVersionV1, Prepare: fixture.request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisionsForPreparedActions(prepared),
	})
	if err != nil || result.ReasonCode != "commands_emitted" || len(result.Commands) != 1 {
		t.Fatalf("Apply = %#v, %v", result, err)
	}
	if result.PlanDigest != prepared.PlanDigest || result.SubjectDigest != prepared.SubjectDigest || result.TrustDigest == "" || result.SemanticDigest != result.TrustDigest || result.Backend != string(fixture.request.Launcher) {
		t.Fatalf("Apply changed the authorized identity: prepared=%#v result=%#v", prepared, result)
	}
	validateApplyResultSchema(t, result)
	if argv := result.Commands[0].Argv; len(argv) < 2 || argv[0] != amq || argv[1] != "coop" {
		t.Fatalf("pane command does not run the requested amq: %#v", result.Commands[0])
	}
	identity, err := fsq.SnapshotDeliveryRoot(fixture.request.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(fixture.request.Target.SessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	ticket, err := internallaunch.LoadExecutionTicket(root, "claude")
	if err != nil || ticket.AMQExecutable != amq {
		t.Fatalf("ticket amq executable = %q, %v; want %q", ticket.AMQExecutable, err, amq)
	}
}

func TestApplyProvisionsMultiSeatRosterAtomically(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	fixture.request.CallerContext = map[string]string{
		"discovery_fingerprint": "sha256:abc", "namespace": "squad-v2", "policy_generation": "7",
		"task_generation": "3", "run_id": "run-42", "evidence_chain": "chain-9",
	}
	wantCallerContext := cloneStringMap(fixture.request.CallerContext)
	wrapperPath := filepath.Join(t.TempDir(), "seat-wrapper")
	if err := os.WriteFile(wrapperPath, []byte("wrapper"), 0o700); err != nil {
		t.Fatal(err)
	}
	injector := filepath.Join(t.TempDir(), "injector")
	if err := os.WriteFile(injector, []byte("injector"), 0o700); err != nil {
		t.Fatal(err)
	}
	runnable := fixture.request.Intent.Participants[0]
	runnable.Wrapper = &WrapperV1{Executable: wrapperPath, Args: []string{"--profile", "lead"}}
	runnable.InitialInput = &InitialInputV1{Kind: InitialInputArgument, Text: "generated bootstrap"}
	runnable.Execution = &ExecutionOptionsV1{
		RequireWake: true, NoGitignore: true,
		Wake: WakeOptionsV1{Mode: WakeEnabled, Injector: &InjectorOptionsV1{Mode: InjectorRaw, Via: injector, Args: []string{"send"}}},
		Integrations: IntegrationsV1{Symphony: &SymphonyOptionsV1{
			Events: []SymphonyEvent{SymphonyAfterCreate, SymphonyBeforeRun, SymphonyAfterRun, SymphonyBeforeRemove}, WorkspaceKey: "team-17",
		}},
	}
	reviewer := runnable
	reviewer.Handle = "reviewer"
	fixture.request.Intent.Participants = []ParticipantV1{
		{Handle: "operator", Runnable: false}, runnable, reviewer,
	}
	prepared, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	decisions := decisionsForPreparedActions(prepared)
	result, err := Apply(context.Background(), ApplyRequestV1{
		RequestVersion: RequestVersionV1, Prepare: fixture.request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisions,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != "action_required" || result.ReasonCode != "commands_emitted" || len(result.Commands) != 2 {
		t.Fatalf("commands Apply result = %#v", result)
	}
	if result.SubjectDigest != prepared.SubjectDigest {
		t.Fatalf("Apply authorization subject = %q, want accepted %q", result.SubjectDigest, prepared.SubjectDigest)
	}
	if !reflect.DeepEqual(result.CallerContext, wantCallerContext) {
		t.Fatalf("Apply caller context = %#v, want %#v", result.CallerContext, wantCallerContext)
	}
	fixture.request.CallerContext["run_id"] = "mutated-after-apply"
	if result.CallerContext["run_id"] != "run-42" {
		t.Fatalf("Apply result aliases request caller context: %#v", result.CallerContext)
	}
	if !slices.Equal(result.Roster.Desired, []string{"claude", "operator", "reviewer"}) ||
		!slices.Equal(result.Roster.Present, result.Roster.Desired) || len(result.Roster.Missing) != 0 || len(result.Roster.Extra) != 0 {
		t.Fatalf("published Apply roster = %#v", result.Roster)
	}
	for _, handle := range []string{"operator", "claude", "reviewer"} {
		for _, leaf := range fsq.RequiredMailboxLeaves() {
			info, err := os.Stat(filepath.Join(fixture.request.Target.SessionRoot, "agents", handle, filepath.FromSlash(string(leaf))))
			if err != nil || !info.IsDir() {
				t.Fatalf("published mailbox %s/%s: info=%v err=%v", handle, leaf, info, err)
			}
		}
	}
	identity, err := fsq.SnapshotDeliveryRoot(fixture.request.Target.SessionRoot)
	if err != nil {
		t.Fatal(err)
	}
	root, err := fsq.OpenDeliveryRoot(fixture.request.Target.SessionRoot, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	wantOptions := toInternalExecutionOptions(*runnable.Execution)
	wantOptions = internallaunch.CanonicalExecutionOptions(&wantOptions)
	for _, handle := range []string{"claude", "reviewer"} {
		ticket, err := internallaunch.LoadExecutionTicket(root, handle)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(ticket.Execution, &wantOptions) {
			t.Fatalf("%s ticket execution options = %#v, want %#v", handle, ticket.Execution, wantOptions)
		}
		if !reflect.DeepEqual(ticket.CallerContext, wantCallerContext) {
			t.Fatalf("%s ticket caller context = %#v, want %#v", handle, ticket.CallerContext, wantCallerContext)
		}
		if len(ticket.TargetArgv) == 0 || ticket.TargetArgv[len(ticket.TargetArgv)-1] != "generated bootstrap" {
			t.Fatalf("%s ticket did not preserve the final initial argument: %#v", handle, ticket.TargetArgv)
		}
		canonicalProvider, err := filepath.EvalSymlinks(runnable.Executable)
		if err != nil {
			t.Fatal(err)
		}
		if ticket.ProviderExecutable != canonicalProvider || ticket.Wrapper == nil || ticket.Wrapper.Executable != wrapperPath ||
			!slices.Equal(ticket.TargetArgv[:3], []string{wrapperPath, "--profile", "lead"}) || ticket.TargetArgv[3] != runnable.Executable {
			t.Fatalf("%s ticket wrapper/provider boundary = %#v", handle, ticket)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(fixture.request.Target.SessionRoot))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".amq-session-") {
			t.Fatalf("Apply leaked staging child %q", entry.Name())
		}
	}
}

func TestConcurrentApplyPublishesOneInitializedSession(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
	prepared, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	request := ApplyRequestV1{
		RequestVersion: RequestVersionV1, Prepare: fixture.request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []DecisionV1{},
	}
	start := make(chan struct{})
	results := make(chan ApplyResultV1, 2)
	errors := make(chan error, 2)
	var wait sync.WaitGroup
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			result, applyErr := Apply(context.Background(), request)
			results <- result
			errors <- applyErr
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	close(errors)
	for applyErr := range errors {
		if applyErr != nil {
			t.Fatal(applyErr)
		}
	}
	counts := map[string]int{}
	for result := range results {
		counts[result.Outcome+":"+result.ReasonCode]++
	}
	if counts["provisioned_no_runnable:"] != 1 || counts["action_required:subject_changed"] != 1 {
		t.Fatalf("concurrent Apply outcomes = %#v", counts)
	}
	for _, leaf := range fsq.RequiredMailboxLeaves() {
		if info, err := os.Stat(filepath.Join(fixture.request.Target.SessionRoot, "agents", "operator", filepath.FromSlash(string(leaf)))); err != nil || !info.IsDir() {
			t.Fatalf("single-winner mailbox %s: info=%v err=%v", leaf, info, err)
		}
	}
}

func TestPrepareIsZeroWriteAndApplyRejectsStaleSubject(t *testing.T) {
	t.Run("existing session", func(t *testing.T) {
		fixture := newPublicPrepareFixture(t, true)
		prepared, err := Prepare(context.Background(), fixture.request)
		if err != nil {
			t.Fatal(err)
		}
		changed := fixture.request
		changed.Intent.Participants = slices.Clone(changed.Intent.Participants)
		participant := changed.Intent.Participants[0]
		execution := *participant.Execution
		execution.NoGitignore = !execution.NoGitignore
		participant.Execution = &execution
		changed.Intent.Participants[0] = participant
		before := applyTreeFingerprint(t, fixture.root, nil)
		result, err := Apply(context.Background(), ApplyRequestV1{
			RequestVersion: RequestVersionV1, Prepare: changed,
			SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisionsForPreparedActions(prepared),
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.Outcome != "action_required" || result.ReasonCode != "subject_changed" {
			t.Fatalf("stale Apply result = %#v", result)
		}
		allowed := map[string]bool{
			"mail/collab/meta/launch":            true,
			"mail/collab/meta/launch/lease.lock": true,
		}
		after := applyTreeFingerprint(t, fixture.root, allowed)
		if before != after {
			t.Fatalf("stale Apply changed durable state: before=%s after=%s", before, after)
		}
		if _, err := os.Stat(filepath.Join(fixture.request.Target.SessionRoot, "meta", "launch", "lease.json")); !os.IsNotExist(err) {
			t.Fatalf("stale Apply retained lease record: %v", err)
		}
	})

	t.Run("changed wrapper", func(t *testing.T) {
		fixture := newPublicPrepareFixture(t, true)
		fixture.request.Intent.Participants[0].Wrapper = &WrapperV1{
			Executable: writePublicTestWrapper(t), Args: []string{"--profile", "lead"},
		}
		prepared, err := Prepare(context.Background(), fixture.request)
		if err != nil {
			t.Fatal(err)
		}
		changed := fixture.request
		changed.Intent.Participants = slices.Clone(changed.Intent.Participants)
		participant := changed.Intent.Participants[0]
		participant.Wrapper = &WrapperV1{Executable: participant.Wrapper.Executable, Args: []string{"--profile", "reviewer"}}
		changed.Intent.Participants[0] = participant
		before := applyTreeFingerprint(t, fixture.root, nil)
		result, err := Apply(context.Background(), ApplyRequestV1{
			RequestVersion: RequestVersionV1, Prepare: changed,
			SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: decisionsForPreparedActions(prepared),
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.Outcome != "action_required" || result.ReasonCode != "subject_changed" {
			t.Fatalf("changed wrapper Apply = %#v", result)
		}
		allowed := map[string]bool{"mail/collab/meta/launch": true, "mail/collab/meta/launch/lease.lock": true}
		if after := applyTreeFingerprint(t, fixture.root, allowed); before != after {
			t.Fatalf("changed wrapper Apply mutated state: before=%s after=%s", before, after)
		}
	})

	t.Run("absent session", func(t *testing.T) {
		fixture := newPublicPrepareFixture(t, false)
		fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
		prepared, err := Prepare(context.Background(), fixture.request)
		if err != nil {
			t.Fatal(err)
		}
		changed := fixture.request
		changed.Intent.Participants = []ParticipantV1{{Handle: "reviewer", Runnable: false}}
		before := applyTreeFingerprint(t, fixture.root, nil)
		result, err := Apply(context.Background(), ApplyRequestV1{
			RequestVersion: RequestVersionV1, Prepare: changed,
			SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []DecisionV1{},
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.ReasonCode != "subject_changed" {
			t.Fatalf("absent stale Apply result = %#v", result)
		}
		digest := sha256.Sum256([]byte("collab"))
		lock := "mail/meta/launch/create-" + hex.EncodeToString(digest[:12]) + ".lock"
		allowed := map[string]bool{"mail/meta": true, "mail/meta/launch": true, lock: true}
		if after := applyTreeFingerprint(t, fixture.root, allowed); before != after {
			t.Fatalf("absent stale Apply changed durable state: before=%s after=%s", before, after)
		}
		if _, err := os.Stat(fixture.request.Target.SessionRoot); !os.IsNotExist(err) {
			t.Fatalf("stale Apply published absent session: %v", err)
		}
	})
}

func TestApplyOmittedSubjectSchemaUsesV1AndRecommendsReprepare(t *testing.T) {
	fixture := newPublicPrepareFixture(t, false)
	fixture.request.Intent.Participants = []ParticipantV1{{Handle: "operator", Runnable: false}}
	internalRequest, dependencies, err := prepareInputs(fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	internalRequest.SubjectSchema = internallaunch.SubjectSchemaV1
	legacyInternal, err := internallaunch.Prepare(context.Background(), internalRequest, dependencies)
	if err != nil {
		t.Fatal(err)
	}
	legacy := fromInternalPrepareResult(legacyInternal)
	if legacy.SubjectSchema != SubjectSchemaV1 {
		t.Fatalf("legacy Prepare schema = %d", legacy.SubjectSchema)
	}
	raw, err := json.Marshal(struct {
		RequestVersion int              `json:"request_version"`
		Prepare        PrepareRequestV1 `json:"prepare"`
		SubjectDigest  string           `json:"subject_digest"`
		Decisions      []DecisionV1     `json:"decisions"`
	}{RequestVersionV1, fixture.request, legacy.SubjectDigest, []DecisionV1{}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := DecodeApplyRequestV1(raw)
	if err != nil {
		t.Fatal(err)
	}
	if request.SubjectSchema != 0 {
		t.Fatalf("omitted subject_schema decoded as %d", request.SubjectSchema)
	}
	result, err := Apply(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome == "action_required" && result.ReasonCode == "subject_changed" {
		t.Fatalf("legacy Apply spuriously changed subject: %#v", result)
	}
	if result.SubjectSchema != SubjectSchemaV1 || !reflect.DeepEqual(result.Hints, []ResultHintV1{HintReprepareRecommended}) {
		t.Fatalf("legacy Apply migration result = %#v", result)
	}
	upgraded, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	if upgraded.SubjectSchema != SubjectSchemaV2 || upgraded.SubjectDigest == legacy.SubjectDigest {
		t.Fatalf("re-Prepare did not upgrade schema: legacy=%#v upgraded=%#v", legacy, upgraded)
	}
}

func TestApplyReportsRosterDriftWithoutDeletingHistory(t *testing.T) {
	fixture := newPublicPrepareFixture(t, true)
	if err := fsq.EnsureAgentDirs(fixture.request.Target.SessionRoot, "operator"); err != nil {
		t.Fatal(err)
	}
	config := []byte(`{"version":1,"agents":["claude","operator"]}`)
	if err := os.WriteFile(filepath.Join(fixture.request.Target.SessionRoot, "meta", "config.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	historyPath := filepath.Join(fixture.request.Target.SessionRoot, "agents", "operator", "inbox", "cur", "history.json")
	history := []byte("preserved-history")
	if err := os.WriteFile(historyPath, history, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(fixture.request.Target.SessionRoot, "agents", "operator", "receipts")); err != nil {
		t.Fatal(err)
	}
	operatorRoot := filepath.Join(fixture.request.Target.SessionRoot, "agents", "operator")
	operatorBefore := applyTreeFingerprint(t, operatorRoot, nil)
	fixture.request.Intent.Participants = []ParticipantV1{
		{Handle: "claude", Runnable: false},
		{Handle: "reviewer", Runnable: false},
	}
	prepared, err := Prepare(context.Background(), fixture.request)
	if err != nil {
		t.Fatal(err)
	}
	result, err := Apply(context.Background(), ApplyRequestV1{
		RequestVersion: RequestVersionV1, Prepare: fixture.request,
		SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: []DecisionV1{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Outcome != "provisioned_no_runnable" ||
		!slices.Equal(result.Roster.Desired, []string{"claude", "reviewer"}) ||
		!slices.Equal(result.Roster.Present, []string{"claude", "reviewer"}) ||
		len(result.Roster.Missing) != 0 || !slices.Equal(result.Roster.Extra, []string{"operator"}) {
		t.Fatalf("Apply roster drift = %#v", result.Roster)
	}
	if got, err := os.ReadFile(historyPath); err != nil || !bytes.Equal(got, history) {
		t.Fatalf("removed participant history changed: got=%q err=%v", got, err)
	}
	if operatorAfter := applyTreeFingerprint(t, operatorRoot, nil); operatorAfter != operatorBefore {
		t.Fatalf("Apply repaired or changed removed participant: before=%s after=%s", operatorBefore, operatorAfter)
	}
}

func TestApplyRequiresExactRequestLocalDecisions(t *testing.T) {
	tests := []struct {
		name      string
		decisions func(PrepareResultV1) []DecisionV1
		reason    string
	}{
		{name: "missing", decisions: func(PrepareResultV1) []DecisionV1 { return []DecisionV1{} }, reason: "decisions_incomplete"},
		{name: "unknown action", decisions: func(prepared PrepareResultV1) []DecisionV1 {
			return []DecisionV1{{ActionID: "sha256:" + strings.Repeat("0", 64), Choice: DecisionTrustExactSubject}}
		}, reason: "decision_unknown_action"},
		{name: "disallowed", decisions: func(prepared PrepareResultV1) []DecisionV1 {
			return []DecisionV1{{ActionID: prepared.RequiredActions[0].ActionID, Choice: DecisionFreshOnce}}
		}, reason: "decision_disallowed"},
		{name: "declined", decisions: func(prepared PrepareResultV1) []DecisionV1 {
			return []DecisionV1{{ActionID: prepared.RequiredActions[0].ActionID, Choice: DecisionDeny}}
		}, reason: "decision_declined"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPublicPrepareFixture(t, true)
			prepared, err := Prepare(context.Background(), fixture.request)
			if err != nil {
				t.Fatal(err)
			}
			before := applyTreeFingerprint(t, fixture.root, nil)
			result, err := Apply(context.Background(), ApplyRequestV1{
				RequestVersion: RequestVersionV1, Prepare: fixture.request,
				SubjectSchema: prepared.SubjectSchema, SubjectDigest: prepared.SubjectDigest, Decisions: test.decisions(prepared),
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != "action_required" || result.ReasonCode != test.reason {
				t.Fatalf("decision refusal = %#v", result)
			}
			allowed := map[string]bool{
				"mail/collab/meta/launch":            true,
				"mail/collab/meta/launch/lease.lock": true,
			}
			if after := applyTreeFingerprint(t, fixture.root, allowed); before != after {
				t.Fatalf("decision refusal changed durable state: before=%s after=%s", before, after)
			}
			if _, err := os.Stat(filepath.Join(fixture.root, "provider-probed")); !os.IsNotExist(err) {
				t.Fatalf("decision refusal executed provider: %v", err)
			}
		})
	}
}

func decisionsForPreparedActions(prepared PrepareResultV1) []DecisionV1 {
	result := make([]DecisionV1, 0, len(prepared.RequiredActions))
	for _, action := range prepared.RequiredActions {
		result = append(result, DecisionV1{ActionID: action.ActionID, Choice: action.AllowedDecisions[0]})
	}
	return result
}

func applyTreeFingerprint(t *testing.T, root string, allowed map[string]bool) string {
	t.Helper()
	var snapshot bytes.Buffer
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if allowed[relative] {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		snapshot.WriteString(relative)
		snapshot.WriteByte(0)
		snapshot.WriteString(info.Mode().String())
		snapshot.WriteByte(0)
		if entry.Type().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			snapshot.Write(data)
		}
		snapshot.WriteByte(0)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(snapshot.Bytes())
	return hex.EncodeToString(sum[:])
}
