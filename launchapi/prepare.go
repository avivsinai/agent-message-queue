package launchapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"

	"github.com/avivsinai/agent-message-queue/internal/codexlaunch"
)

// Prepare validates and compiles caller intent, then inspects the exact target
// without creating or changing filesystem, trust, lease, or backend state.
func Prepare(ctx context.Context, request PrepareRequestV1) (PrepareResultV1, error) {
	result, _, err := PrepareDetailed(ctx, request)
	return result, err
}

type PrepareExecutableIdentity struct {
	Requested string
	Consulted string
	Identity  json.RawMessage
}

type PrepareParticipantDetails struct {
	Handle             string
	Executable         *PrepareExecutableIdentity
	Wrapper            *PrepareExecutableIdentity
	ApprovalReviewer   string
	TerminalOnlyReason string
	BypassArgs         []string
}

type PrepareDetails struct {
	Participants []PrepareParticipantDetails
}

func fromInternalPrepareDetails(result internallaunch.PrepareResult) PrepareDetails {
	cloneExecutable := func(value *internallaunch.ConsultedExecutable) *PrepareExecutableIdentity {
		if value == nil {
			return nil
		}
		return &PrepareExecutableIdentity{Requested: value.Requested, Consulted: value.Consulted, Identity: append(json.RawMessage(nil), value.Identity...)}
	}
	details := PrepareDetails{Participants: make([]PrepareParticipantDetails, 0, len(result.Participants))}
	for _, participant := range result.Participants {
		details.Participants = append(details.Participants, PrepareParticipantDetails{Handle: participant.Handle,
			Executable: cloneExecutable(participant.Executable), Wrapper: cloneExecutable(participant.Wrapper),
			ApprovalReviewer: participant.ApprovalReviewer, TerminalOnlyReason: participant.TerminalOnlyReason,
			BypassArgs: slices.Clone(participant.BypassArgs)})
	}
	return details
}

// PrepareDetailed returns the V1 result and launchapi-owned trust facts from
// the same internal result. This does not add fields to the V1 wire contract.
func PrepareDetailed(ctx context.Context, request PrepareRequestV1) (PrepareResultV1, PrepareDetails, error) {
	if err := request.Validate(); err != nil {
		return PrepareResultV1{}, PrepareDetails{}, err
	}
	internalRequest, dependencies, err := prepareInputs(request)
	if err != nil {
		return PrepareResultV1{}, PrepareDetails{}, err
	}
	internalResult, err := internallaunch.Prepare(ctx, internalRequest, dependencies)
	if err != nil {
		return PrepareResultV1{}, PrepareDetails{}, err
	}
	return fromInternalPrepareResult(internalResult), fromInternalPrepareDetails(internalResult), nil
}

func prepareInputs(request PrepareRequestV1) (internallaunch.PrepareRequest, internallaunch.PrepareDependencies, error) {
	intentDigest, err := launchIntentDigest(request.Intent)
	if err != nil {
		return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, err
	}
	stateDir, err := internallaunch.DefaultLaunchStateDir()
	if err != nil {
		return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, err
	}
	trustStore, err := internallaunch.OpenSessionTrustStore(stateDir, request.Target.ProjectRoot, request.Target.BaseRoot, request.Target.SessionRoot)
	if err != nil {
		return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, fmt.Errorf("open launch trust store: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, fmt.Errorf("resolve host identity: %w", err)
	}
	if host == "" {
		return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, fmt.Errorf("resolve host identity: empty hostname")
	}
	amqPath, err := os.Executable()
	if err != nil {
		return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, fmt.Errorf("resolve AMQ executable: %w", err)
	}
	// Stored state omits an empty context, so a request with one has none.
	callerContext := cloneStringMap(request.CallerContext)
	if len(callerContext) == 0 {
		callerContext = nil
	}
	internalRequest := internallaunch.PrepareRequest{
		Target: internallaunch.PrepareTarget{
			ProjectRoot: request.Target.ProjectRoot,
			BaseRoot:    request.Target.BaseRoot,
			SessionRoot: request.Target.SessionRoot,
			Session:     request.Target.Session,
		},
		Launcher: request.Launcher, RecoverExitedSeats: request.RecoverExitedSeats, ApprovePi: request.ApprovePi, IntentDigest: intentDigest, SubjectSchema: internallaunch.SubjectSchemaV2,
		Placement: toInternalPlacement(request.Placement), CallerContext: callerContext,
		AMQExecutable:     request.AMQExecutable,
		SeatStatusWarning: slices.Contains(request.Features, FeatureSeatStatusWarning),
		Participants:      make([]internallaunch.PrepareParticipant, 0, len(request.Intent.Participants)),
	}
	for _, participant := range request.Intent.Participants {
		provider := ""
		var committedArgs, bypassArgs []string
		if participant.Runnable {
			provider, err = internallaunch.ValidateStaticProviderInput(participant.Executable, participant.Args, participant.EnvOverlay)
			if err != nil {
				return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, err
			}
			committedArgs, bypassArgs, err = internallaunch.PartitionStaticProviderArgs(provider, participant.Args)
			if err != nil {
				return internallaunch.PrepareRequest{}, internallaunch.PrepareDependencies{}, err
			}
		}
		internalRequest.Participants = append(internalRequest.Participants, toInternalPrepareParticipant(participant, provider, committedArgs, bypassArgs))
	}
	dependencies := internallaunch.PrepareDependencies{
		Backends:     internallaunch.DefaultBackends(),
		AdapterFor:   defaultPrepareAdapter,
		AMQPath:      amqPath,
		TrustStore:   trustStore,
		HostIdentity: host,
	}
	return internalRequest, dependencies, nil
}

func defaultPrepareAdapter(provider, executable string) internallaunch.HarnessAdapter {
	switch provider {
	case internallaunch.ClaudeProvider:
		return internallaunch.NewClaudeAdapter(executable)
	case internallaunch.CodexProvider:
		return codexlaunch.New(executable)
	case internallaunch.CursorProvider:
		return internallaunch.NewCursorAdapter(executable)
	case internallaunch.GrokProvider:
		return internallaunch.NewGrokAdapter(executable)
	case internallaunch.PiProvider:
		return internallaunch.NewPiAdapter(executable)
	case internallaunch.AgyProvider:
		return internallaunch.NewAgyAdapter(executable)
	default:
		return nil
	}
}

func toInternalWorktree(worktree *WorktreeV1) *internallaunch.WorktreeDeclaration {
	if worktree == nil {
		return nil
	}
	return &internallaunch.WorktreeDeclaration{Path: worktree.Path, Base: worktree.Base}
}

func fromInternalWorktree(worktree *internallaunch.WorktreePlan) *WorktreePreviewV1 {
	if worktree == nil {
		return nil
	}
	result := &WorktreePreviewV1{Path: worktree.Path, Action: WorktreeActionV1(worktree.Action),
		BaseRef: worktree.BaseRef, BaseCommit: worktree.BaseCommit, BaseCommitUTC: worktree.BaseCommitUTC, GitIgnored: worktree.GitIgnored}
	if worktree.Facts != nil {
		result.Facts = &WorktreeFactsV1{Branch: worktree.Facts.Branch, Commit: worktree.Facts.Commit, Dirty: worktree.Facts.Dirty}
	}
	if !worktree.GitIgnored {
		result.IgnoreWarning = "worktree path is not ignored; add it to .git/info/exclude"
	}
	return result
}

func toInternalPrepareParticipant(participant ParticipantV1, provider string, committedArgs, bypassArgs []string) internallaunch.PrepareParticipant {
	result := internallaunch.PrepareParticipant{
		Handle: participant.Handle, Runnable: participant.Runnable, Provider: provider,
		Executable: participant.Executable, Args: slices.Clone(committedArgs), BypassArgs: slices.Clone(bypassArgs), EnvOverlay: cloneStringMap(participant.EnvOverlay),
		ResumePolicy: internallaunch.ResumePolicy(participant.ResumePolicy),
		OnLive:       string(participant.OnLive),
	}
	if participant.InitialInput != nil {
		result.InitialInput = &internallaunch.PrepareInitialInput{Kind: internallaunch.InitialInputKind(participant.InitialInput.Kind), Text: participant.InitialInput.Text}
	}
	if participant.ResumeInput != nil {
		result.ResumeInput = &internallaunch.PrepareInitialInput{Kind: internallaunch.InitialInputKind(participant.ResumeInput.Kind), Text: participant.ResumeInput.Text}
	}
	if participant.Wrapper != nil {
		result.Wrapper = &internallaunch.Wrapper{Executable: participant.Wrapper.Executable, Args: slices.Clone(participant.Wrapper.Args)}
	}
	if participant.Cwd != nil {
		result.Cwd = participant.Cwd.Path
	}
	result.Worktree = toInternalWorktree(participant.Worktree)
	if participant.Execution != nil {
		result.Execution = toInternalExecutionOptions(*participant.Execution)
	}
	return result
}

func toInternalExecutionOptions(options ExecutionOptionsV1) internallaunch.PrepareExecutionOptions {
	result := internallaunch.PrepareExecutionOptions{
		RequireWake: options.RequireWake, NoGitignore: options.NoGitignore,
		WakeMode: string(options.Wake.Mode), AuditReason: options.Wake.AuditReason,
	}
	if options.Wake.Injector != nil {
		result.InjectorMode = string(options.Wake.Injector.Mode)
		result.InjectorVia = options.Wake.Injector.Via
		result.InjectorArgs = slices.Clone(options.Wake.Injector.Args)
	}
	if options.Integrations.Symphony != nil {
		result.SymphonyWorkspaceKey = options.Integrations.Symphony.WorkspaceKey
		for _, event := range options.Integrations.Symphony.Events {
			result.SymphonyEvents = append(result.SymphonyEvents, string(event))
		}
	}
	return result
}

func fromInternalPrepareResult(result internallaunch.PrepareResult) PrepareResultV1 {
	public := PrepareResultV1{
		ResultVersion: ResultVersionV1, SubjectSchema: result.SubjectSchema, Outcome: result.Outcome, Reason: result.Reason,
		SubjectDigest: result.SubjectDigest, PlanDigest: result.PlanDigest, TrustDigest: result.TrustDigest,
		PlannedWrites:   make([]PlannedWriteV1, 0, len(result.PlannedWrites)),
		RequiredActions: make([]RequiredActionV1, 0, len(result.RequiredActions)),
		Preview: PreviewV1{
			Target:  TargetV1{ProjectRoot: result.Target.ProjectRoot, BaseRoot: result.Target.BaseRoot, SessionRoot: result.Target.SessionRoot, Session: result.Target.Session},
			Backend: result.Backend, Profile: result.Profile, Authority: slices.Clone(result.Authority),
			Participants: make([]ParticipantPreviewV1, 0, len(result.Participants)),
			Roster: RosterDriftV1{
				Desired: slices.Clone(result.Roster.Desired), Present: slices.Clone(result.Roster.Present),
				Missing: slices.Clone(result.Roster.Missing), Extra: slices.Clone(result.Roster.Extra),
			},
			Capabilities: make([]ProviderCapabilitiesV1, 0),
		},
		Observations: make([]ParticipantObservationV1, 0, len(result.Observations)),
	}
	placement := fromInternalPlacementPreview(result.Placement)
	public.Preview.Placement = &placement
	for _, write := range result.PlannedWrites {
		public.PlannedWrites = append(public.PlannedWrites, PlannedWriteV1{
			WriteID: write.WriteID, Kind: PlannedWriteKindV1(write.Kind), Path: write.Path,
			Handle: write.Handle, SHA256: write.SHA256,
		})
	}
	for _, action := range result.RequiredActions {
		allowed := make([]DecisionChoiceV1, len(action.AllowedDecisions))
		for i, choice := range action.AllowedDecisions {
			allowed[i] = DecisionChoiceV1(choice)
		}
		public.RequiredActions = append(public.RequiredActions, RequiredActionV1{
			ActionID: action.ActionID, Kind: RequiredActionKindV1(action.Kind),
			Handles: slices.Clone(action.Handles), Resources: slices.Clone(action.Resources),
			AllowedDecisions: allowed, ReasonCode: action.ReasonCode, Detail: action.Detail,
			Authority: slices.Clone(action.Authority),
		})
	}
	for _, participant := range result.Participants {
		preview := ParticipantPreviewV1{
			Handle: participant.Handle, Runnable: participant.Runnable, Provider: participant.Provider,
			ResumePolicy: ResumePolicy(participant.ResumePolicy), PlannedOutcome: participant.PlannedOutcome,
			Worktree: fromInternalWorktree(participant.Worktree),
		}
		if participant.ResumeInput != nil {
			preview.ResumeInput = &InitialInputV1{Kind: InitialInputKindV1(participant.ResumeInput.Kind), Text: participant.ResumeInput.Value}
		}
		if participant.Command != nil {
			preview.Command = &CommandV1{
				Argv: slices.Clone(participant.Command.Argv), Cwd: participant.Command.Cwd,
				EnvOverlay: cloneStringMap(participant.Command.EnvOverlay),
			}
		}
		if participant.Runnable {
			execution := fromInternalExecutionOptions(participant.Execution)
			preview.Execution = &execution
		}
		public.Preview.Participants = append(public.Preview.Participants, preview)
	}
	for _, observation := range result.Observations {
		public.Observations = append(public.Observations, ParticipantObservationV1{
			Handle: observation.Handle, Mailbox: observation.Mailbox, Runnable: observation.Runnable,
			Conversation: observation.Conversation, Execution: observation.Execution,
			Resource: observation.Resource, ReasonCode: observation.ReasonCode,
			Disposition: observation.Disposition, StartMode: observation.StartMode, Warning: observation.Warning,
		})
	}
	seenProviders := make(map[string]struct{})
	for _, participant := range result.Participants {
		if !participant.Runnable || participant.Provider == "" {
			continue
		}
		if _, ok := seenProviders[participant.Provider]; ok {
			continue
		}
		seenProviders[participant.Provider] = struct{}{}
		capability := internallaunch.ProviderStaticInputCapabilities(participant.Provider)
		if capability.GrammarVersion == 0 || capability.VerifiedProviderVersion == "" {
			continue
		}
		publicCapability := ProviderCapabilitiesV1{
			Provider: participant.Provider, GrammarVersion: capability.GrammarVersion,
			VerifiedProviderVersion: capability.VerifiedProviderVersion,
			AllowedArgumentForms:    slices.Clone(capability.AllowedArgumentForms),
			ConfigOverrides:         make([]ConfigOverrideCapabilityV1, 0, len(capability.ConfigOverrides)),
			InitialInputKinds:       make([]InitialInputKindV1, 0, len(capability.InitialInputKinds)),
		}
		for _, override := range capability.ConfigOverrides {
			publicCapability.ConfigOverrides = append(publicCapability.ConfigOverrides, ConfigOverrideCapabilityV1{
				Key: override.Key, AllowedValues: slices.Clone(override.AllowedValues),
			})
		}
		for _, kind := range capability.InitialInputKinds {
			publicCapability.InitialInputKinds = append(publicCapability.InitialInputKinds, InitialInputKindV1(kind))
		}
		public.Preview.Capabilities = append(public.Preview.Capabilities, publicCapability)
	}
	slices.SortFunc(public.Preview.Capabilities, func(left, right ProviderCapabilitiesV1) int {
		return strings.Compare(left.Provider, right.Provider)
	})
	return public
}

func fromInternalExecutionOptions(options internallaunch.PrepareExecutionOptions) ExecutionOptionsV1 {
	result := ExecutionOptionsV1{
		RequireWake: options.RequireWake, NoGitignore: options.NoGitignore,
		Wake: WakeOptionsV1{Mode: WakePolicy(options.WakeMode), AuditReason: options.AuditReason},
	}
	if options.InjectorMode != "" {
		result.Wake.Injector = &InjectorOptionsV1{
			Mode: InjectorMode(options.InjectorMode), Via: options.InjectorVia, Args: slices.Clone(options.InjectorArgs),
		}
	}
	if len(options.SymphonyEvents) > 0 || options.SymphonyWorkspaceKey != "" {
		symphony := &SymphonyOptionsV1{WorkspaceKey: options.SymphonyWorkspaceKey}
		for _, event := range options.SymphonyEvents {
			symphony.Events = append(symphony.Events, SymphonyEvent(event))
		}
		result.Integrations.Symphony = symphony
	}
	return result
}

func launchIntentDigest(intent LaunchIntentV1) (string, error) {
	data, err := json.Marshal(intent)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
