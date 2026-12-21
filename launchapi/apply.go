package launchapi

import (
	"context"
	"os"
	"slices"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"
)

// Apply revalidates a prior Prepare subject under launch authority, consumes
// request-local decisions, provisions the participant roster, and runs the
// existing managed reconciliation crash contract.
func Apply(ctx context.Context, request ApplyRequestV1) (ApplyResultV1, error) {
	return apply(ctx, request, nil)
}

// ApplyWithPreflight applies a validated request and runs preflight under the
// session lease before roster or launch mutation.
func ApplyWithPreflight(ctx context.Context, request ApplyRequestV1, preflight func() error) (ApplyResultV1, error) {
	return apply(ctx, request, preflight)
}

func apply(ctx context.Context, request ApplyRequestV1, preflight func() error) (ApplyResultV1, error) {
	if err := request.Validate(); err != nil {
		return ApplyResultV1{}, err
	}
	prepared, dependencies, err := prepareInputs(request.Prepare)
	if err != nil {
		return ApplyResultV1{}, err
	}
	prepared.SubjectSchema = internallaunch.SubjectSchemaV1
	if request.SubjectSchema == SubjectSchemaV2 {
		prepared.SubjectSchema = internallaunch.SubjectSchemaV2
	}
	decisions := make([]internallaunch.ApplyDecision, 0, len(request.Decisions))
	for _, decision := range request.Decisions {
		decisions = append(decisions, internallaunch.ApplyDecision{ActionID: decision.ActionID, Choice: string(decision.Choice)})
	}
	result, err := internallaunch.Apply(ctx, internallaunch.ApplyRequest{
		Prepare: prepared, SubjectDigest: request.SubjectDigest, Decisions: decisions,
	}, internallaunch.ApplyDependencies{
		PrepareDependencies: dependencies, AMQPath: dependencies.AMQPath, GateWarningOutput: os.Stderr, Preflight: preflight,
	})
	if err != nil {
		return ApplyResultV1{}, err
	}
	return fromInternalApplyResult(result), nil
}

func fromInternalApplyResult(result internallaunch.ApplyResult) ApplyResultV1 {
	public := ApplyResultV1{
		ResultVersion: ResultVersionV1, SubjectSchema: result.SubjectSchema, Outcome: result.Outcome, ReasonCode: result.ReasonCode, FailureDetail: result.FailureDetail,
		SubjectDigest: result.SubjectDigest, PlanDigest: result.PlanDigest, TrustDigest: result.TrustDigest,
		SemanticDigest: result.TrustDigest, Backend: result.Backend, Profile: result.Profile,
		Disposition: MutationDispositionV1(result.Disposition), BindingGeneration: result.BindingGeneration,
		Roster: RosterDriftV1{
			Desired: slices.Clone(result.Roster.Desired), Present: slices.Clone(result.Roster.Present),
			Missing: slices.Clone(result.Roster.Missing), Extra: slices.Clone(result.Roster.Extra),
		},
		Observations:  make([]ParticipantObservationV1, 0, len(result.Observations)),
		Commands:      make([]CommandV1, 0, len(result.Commands)),
		FollowUps:     make([]RequiredActionV1, 0, len(result.RequiredActions)),
		Evidence:      make([]EvidenceRefV1, 0, len(result.Evidence)),
		CallerContext: cloneStringMap(result.CallerContext),
	}
	for _, values := range []*[]string{&public.Roster.Desired, &public.Roster.Present, &public.Roster.Missing, &public.Roster.Extra} {
		if *values == nil {
			*values = []string{}
		}
	}
	if public.Observations == nil {
		public.Observations = []ParticipantObservationV1{}
	}
	if public.FollowUps == nil {
		public.FollowUps = []RequiredActionV1{}
	}
	if result.SubjectSchema == SubjectSchemaV1 {
		public.Hints = []ResultHintV1{HintReprepareRecommended}
	}
	for _, evidence := range result.Evidence {
		public.Evidence = append(public.Evidence, fromInternalEvidenceRef(evidence))
	}
	for _, observation := range result.Observations {
		public.Observations = append(public.Observations, ParticipantObservationV1{
			Handle: observation.Handle, Mailbox: observation.Mailbox, Runnable: observation.Runnable,
			Conversation: observation.Conversation, Execution: observation.Execution,
			Resource: observation.Resource, ReasonCode: observation.ReasonCode,
			Disposition: observation.Disposition, StartMode: observation.StartMode, Warning: observation.Warning,
		})
	}
	for _, command := range result.Commands {
		public.Commands = append(public.Commands, CommandV1{
			Argv: slices.Clone(command.Argv), Cwd: command.Cwd, EnvOverlay: cloneStringMap(command.Env),
		})
	}
	for _, action := range result.RequiredActions {
		choices := make([]DecisionChoiceV1, len(action.AllowedDecisions))
		for i, choice := range action.AllowedDecisions {
			choices[i] = DecisionChoiceV1(choice)
		}
		public.FollowUps = append(public.FollowUps, RequiredActionV1{
			ActionID: action.ActionID, Kind: RequiredActionKindV1(action.Kind), Handles: slices.Clone(action.Handles),
			Resources: slices.Clone(action.Resources), AllowedDecisions: choices, ReasonCode: action.ReasonCode, Detail: action.Detail,
			Authority: slices.Clone(action.Authority),
		})
	}
	return public
}

func fromInternalEvidenceRef(evidence internallaunch.EvidenceRef) EvidenceRefV1 {
	return EvidenceRefV1{
		EvidenceVersion: evidence.EvidenceVersion, ID: evidence.ID, Kind: string(evidence.Kind),
		SHA256: evidence.SHA256, ObservedAt: evidence.ObservedAt,
		CallerContext: cloneStringMap(evidence.CallerContext),
	}
}
