// Package launchapi defines AMQ's versioned public launch-intent contract.
// Runtime plans, roots, leases, bindings, journals, and backend mutation stay
// owned by internal/launch and are not represented by caller-writable types.
package launchapi

import "time"

const (
	IntentVersionV1  = 1
	RequestVersionV1 = 1
	ResultVersionV1  = 1
	SubjectSchemaV1  = 1
	SubjectSchemaV2  = 2
)

type ResultHintV1 string

const HintReprepareRecommended ResultHintV1 = "reprepare_recommended"

type MutationDispositionV1 string

const (
	MutationDispositionNotAppliedV1 MutationDispositionV1 = "not_applied"
	MutationDispositionCommittedV1  MutationDispositionV1 = "committed"
	MutationDispositionUncertainV1  MutationDispositionV1 = "uncertain"
)

const (
	PrepareOutcomeReady          = "ready"
	PrepareOutcomeActionRequired = "action_required"
	PrepareOutcomeUnsupported    = "unsupported"
)

type ResumePolicy string

const (
	ResumePolicyResume   ResumePolicy = "resume"
	ResumePolicyFresh    ResumePolicy = "fresh"
	ResumePolicyDisabled ResumePolicy = "disabled"
)

type OnLivePolicyV1 string

const (
	OnLiveRefuse OnLivePolicyV1 = "refuse"
	OnLiveKeep   OnLivePolicyV1 = "keep"
)

type WorkingDirectoryKind string

const (
	WorkingDirectoryRelative WorkingDirectoryKind = "relative"
	WorkingDirectoryAbsolute WorkingDirectoryKind = "absolute"
)

type WakePolicy string

const (
	WakeEnabled  WakePolicy = "enabled"
	WakeDisabled WakePolicy = "disabled"
)

type InjectorMode string

const (
	InjectorAuto         InjectorMode = "auto"
	InjectorRaw          InjectorMode = "raw"
	InjectorPaste        InjectorMode = "paste"
	InjectorNone         InjectorMode = "none"
	InjectorClaudeNative InjectorMode = "claude-native"
)

// SymphonyEvent is retained only for launchapi v1 JSON wire compatibility; Symphony integration was removed.
type SymphonyEvent string

const (
	SymphonyAfterCreate  SymphonyEvent = "after_create"
	SymphonyBeforeRun    SymphonyEvent = "before_run"
	SymphonyAfterRun     SymphonyEvent = "after_run"
	SymphonyBeforeRemove SymphonyEvent = "before_remove"
)

type LaunchIntentV1 struct {
	IntentVersion int             `json:"intent_version"`
	Participants  []ParticipantV1 `json:"participants"`
}

type ParticipantV1 struct {
	Handle       string              `json:"handle"`
	Runnable     bool                `json:"runnable"`
	Executable   string              `json:"executable,omitempty"`
	Args         []string            `json:"args,omitempty"`
	Wrapper      *WrapperV1          `json:"wrapper,omitempty"`
	InitialInput *InitialInputV1     `json:"initial_input,omitempty"`
	Cwd          *WorkingDirectoryV1 `json:"cwd,omitempty"`
	Worktree     *WorktreeV1         `json:"worktree,omitempty"`
	EnvOverlay   map[string]string   `json:"env_overlay,omitempty"`
	ResumePolicy ResumePolicy        `json:"resume_policy,omitempty"`
	Execution    *ExecutionOptionsV1 `json:"execution,omitempty"`
	OnLive       OnLivePolicyV1      `json:"on_live,omitempty"`
}

type WrapperV1 struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args,omitempty"`
}

// WorktreeV1 selects a worktree instead of a caller-supplied cwd. Base is
// optional; when omitted, creation uses local origin/HEAD, else HEAD.
type WorktreeV1 struct {
	Path string `json:"path"`
	Base string `json:"base,omitempty"`
}

type WorktreeActionV1 string

const (
	WorktreeCreateV1 WorktreeActionV1 = "create"
	WorktreeReuseV1  WorktreeActionV1 = "reuse"
)

type WorktreeFactsV1 struct {
	Branch string `json:"branch,omitempty"`
	Commit string `json:"commit,omitempty"`
	Dirty  bool   `json:"dirty"`
}

type WorktreePreviewV1 struct {
	Path          string           `json:"path"`
	Action        WorktreeActionV1 `json:"action"`
	BaseRef       string           `json:"base_ref,omitempty"`
	BaseCommit    string           `json:"base_commit,omitempty"`
	BaseCommitUTC time.Time        `json:"base_commit_time,omitzero"`
	GitIgnored    bool             `json:"git_ignored"`
	IgnoreWarning string           `json:"ignore_warning,omitempty"`
	Facts         *WorktreeFactsV1 `json:"facts,omitempty"`
}

type WorkingDirectoryV1 struct {
	Kind WorkingDirectoryKind `json:"kind"`
	Path string               `json:"path"`
}

type ExecutionOptionsV1 struct {
	RequireWake  bool           `json:"require_wake"`
	NoGitignore  bool           `json:"no_gitignore"`
	Wake         WakeOptionsV1  `json:"wake"`
	Integrations IntegrationsV1 `json:"integrations,omitempty"`
}

type WakeOptionsV1 struct {
	Mode        WakePolicy         `json:"mode"`
	AuditReason string             `json:"audit_reason,omitempty"`
	Injector    *InjectorOptionsV1 `json:"injector,omitempty"`
}

type IntegrationsV1 struct {
	// Symphony is accepted on JSON unmarshal for launchapi v1 wire compatibility and ignored; Symphony integration was removed.
	Symphony *SymphonyOptionsV1 `json:"symphony,omitempty"`
}

type InjectorOptionsV1 struct {
	Mode InjectorMode `json:"mode"`
	Via  string       `json:"via,omitempty"`
	Args []string     `json:"args,omitempty"`
}

// SymphonyOptionsV1 is retained only for launchapi v1 JSON wire compatibility; Symphony integration was removed.
type SymphonyOptionsV1 struct {
	Events       []SymphonyEvent `json:"events"`
	WorkspaceKey string          `json:"workspace_key,omitempty"`
}

type TargetV1 struct {
	ProjectRoot string `json:"project_root"`
	BaseRoot    string `json:"base_root,omitempty"`
	SessionRoot string `json:"session_root"`
	Session     string `json:"session"`
}

type PlacementTargetV1 string
type PlacementLayoutV1 string

const (
	PlacementCurrentWindow PlacementTargetV1 = "current_window"
	PlacementNewWindow     PlacementTargetV1 = "new_window"
	PlacementSession       PlacementTargetV1 = "session"

	PlacementColumns PlacementLayoutV1 = "columns"
	PlacementRows    PlacementLayoutV1 = "rows"
	PlacementTiled   PlacementLayoutV1 = "tiled"
	PlacementMain    PlacementLayoutV1 = "main"
)

type PlacementV1 struct {
	Target       PlacementTargetV1 `json:"target"`
	Layout       PlacementLayoutV1 `json:"layout"`
	StaggerMS    int               `json:"stagger_ms,omitempty"`
	LauncherPane string            `json:"launcher_pane,omitempty"`
}

type PlacementPreviewV1 struct {
	Requested  *PlacementV1 `json:"requested,omitempty"`
	Effective  PlacementV1  `json:"effective"`
	Supported  bool         `json:"supported"`
	ReasonCode string       `json:"reason_code,omitempty"`
}

type PrepareRequestV1 struct {
	RequestVersion     int      `json:"request_version"`
	Target             TargetV1 `json:"target"`
	Launcher           string   `json:"launcher"`
	RecoverExitedSeats bool     `json:"recover_exited_seats,omitempty"`
	// ApprovePi asks the pi adapter for process-local project approval. It is
	// caller input, never part of a repository's committed launch declaration.
	ApprovePi     bool              `json:"approve_pi,omitempty"`
	Placement     *PlacementV1      `json:"placement,omitempty"`
	CallerContext map[string]string `json:"caller_context,omitempty"`
	Intent        LaunchIntentV1    `json:"intent"`
	// AMQExecutable names the AMQ binary that managed panes run. It is
	// absolute or found on PATH and must not be project-contained. Empty
	// means the running executable.
	AMQExecutable string `json:"amq_executable,omitempty"`
	// Features requests optional result fields for this Prepare and its Apply.
	Features []string `json:"features,omitempty"`
}

type RequiredActionKindV1 string

const (
	RequiredActionTrustConfirmation     RequiredActionKindV1 = "trust_confirmation"
	RequiredActionStaleConversation     RequiredActionKindV1 = "stale_conversation_decision"
	RequiredActionRebindConfirmation    RequiredActionKindV1 = "rebind_confirmation"
	RequiredActionUnsupportedCapability RequiredActionKindV1 = "unsupported_capability_ack"
)

type DecisionChoiceV1 string

const (
	DecisionTrustExactSubject DecisionChoiceV1 = "trust_exact_subject"
	DecisionDeny              DecisionChoiceV1 = "deny"
	DecisionFreshOnce         DecisionChoiceV1 = "fresh_once"
	DecisionAbort             DecisionChoiceV1 = "abort"
	DecisionCloseOld          DecisionChoiceV1 = "close_old"
	DecisionLeaveOld          DecisionChoiceV1 = "leave_old"
	DecisionAcceptDegraded    DecisionChoiceV1 = "accept_degraded"
)

// RequiredActionV1 describes one decision required before Apply. Authority is
// the exact scope that the selected decision grants; callers display it with
// the choice instead of deriving permission from the action kind alone.
type RequiredActionV1 struct {
	Detail           string               `json:"detail,omitempty"`
	Authority        []string             `json:"authority,omitempty"`
	ActionID         string               `json:"action_id"`
	Kind             RequiredActionKindV1 `json:"kind"`
	Handles          []string             `json:"handles,omitempty"`
	Resources        []string             `json:"resources,omitempty"`
	AllowedDecisions []DecisionChoiceV1   `json:"allowed_decisions"`
	ReasonCode       string               `json:"reason_code"`
}

type CommandV1 struct {
	Argv       []string          `json:"argv"`
	Cwd        string            `json:"cwd"`
	EnvOverlay map[string]string `json:"env_overlay,omitempty"`
}

type RosterDriftV1 struct {
	Desired []string `json:"desired"`
	Present []string `json:"present"`
	Missing []string `json:"missing"`
	Extra   []string `json:"extra"`
}

type ParticipantPreviewV1 struct {
	Handle         string              `json:"handle"`
	Runnable       bool                `json:"runnable"`
	Provider       string              `json:"provider,omitempty"`
	Command        *CommandV1          `json:"command,omitempty"`
	ResumePolicy   ResumePolicy        `json:"resume_policy,omitempty"`
	Execution      *ExecutionOptionsV1 `json:"execution,omitempty"`
	Worktree       *WorktreePreviewV1  `json:"worktree,omitempty"`
	PlannedOutcome string              `json:"planned_outcome"`
}

// PreviewV1 is the exact prepared subject. Authority describes the launch as
// a whole, including commands and resume behavior; RequiredActionV1.Authority
// describes any additional decision-specific grant.
type PreviewV1 struct {
	Target       TargetV1                 `json:"target"`
	Backend      string                   `json:"backend"`
	Profile      string                   `json:"profile"`
	Authority    []string                 `json:"authority,omitempty"`
	Participants []ParticipantPreviewV1   `json:"participants"`
	Roster       RosterDriftV1            `json:"roster"`
	Capabilities []ProviderCapabilitiesV1 `json:"capabilities"`
	Placement    *PlacementPreviewV1      `json:"placement,omitempty"`
}

type InitialInputKindV1 string

const (
	InitialInputArgument InitialInputKindV1 = "argument"
	InitialInputStdin    InitialInputKindV1 = "stdin"
	InitialInputFile     InitialInputKindV1 = "file"
)

const MaxInitialInputBytes = 256 * 1024

type InitialInputV1 struct {
	Kind InitialInputKindV1 `json:"kind"`
	Text string             `json:"text"`
}

type InitialInputErrorCode string

const (
	InitialInputInvalidUTF8 InitialInputErrorCode = "initial_input_invalid_utf8"
	InitialInputControl     InitialInputErrorCode = "initial_input_control"
	InitialInputLeadingDash InitialInputErrorCode = "initial_input_leading_dash"
)

// InitialInputValidationError is returned before Prepare inspects or mutates
// any target state when bootstrap text cannot be safely carried as one argv
// argument.
type InitialInputValidationError struct {
	Code   InitialInputErrorCode
	Detail string
}

func (e *InitialInputValidationError) Error() string {
	if e == nil {
		return "initial input validation failed"
	}
	if e.Detail == "" {
		return string(e.Code)
	}
	return string(e.Code) + ": " + e.Detail
}

type ConfigOverrideCapabilityV1 struct {
	Key           string   `json:"key"`
	AllowedValues []string `json:"allowed_values"`
}

type ProviderCapabilitiesV1 struct {
	Provider                string                       `json:"provider"`
	GrammarVersion          int                          `json:"grammar_version"`
	VerifiedProviderVersion string                       `json:"verified_provider_version"`
	AllowedArgumentForms    []string                     `json:"allowed_argument_forms"`
	ConfigOverrides         []ConfigOverrideCapabilityV1 `json:"config_overrides"`
	InitialInputKinds       []InitialInputKindV1         `json:"initial_input_kinds"`
}

type ParticipantObservationV1 struct {
	Handle       string `json:"handle"`
	Mailbox      string `json:"mailbox"`
	Runnable     bool   `json:"runnable"`
	Conversation string `json:"conversation"`
	Execution    string `json:"execution"`
	Resource     string `json:"resource"`
	ReasonCode   string `json:"reason_code,omitempty"`
	Disposition  string `json:"disposition,omitempty"`
	StartMode    string `json:"start_mode,omitempty"`
	Warning      string `json:"warning,omitempty"`
}

type PlannedWriteKindV1 string

const (
	PlannedWriteCreateBaseRoot PlannedWriteKindV1 = "create_base_root"
	PlannedWriteInitialInput   PlannedWriteKindV1 = "write_initial_input"
)

type PlannedWriteV1 struct {
	WriteID string             `json:"write_id"`
	Kind    PlannedWriteKindV1 `json:"kind"`
	Path    string             `json:"path"`
	Handle  string             `json:"handle,omitempty"`
	SHA256  string             `json:"sha256,omitempty"`
}

type PrepareResultV1 struct {
	ResultVersion   int                        `json:"result_version"`
	SubjectSchema   int                        `json:"subject_schema"`
	Outcome         string                     `json:"outcome"`
	Reason          string                     `json:"reason,omitempty"`
	Evidence        string                     `json:"evidence,omitempty"`
	SubjectDigest   string                     `json:"subject_digest"`
	PlanDigest      string                     `json:"plan_digest"`
	TrustDigest     string                     `json:"trust_digest"`
	PlannedWrites   []PlannedWriteV1           `json:"planned_writes"`
	RequiredActions []RequiredActionV1         `json:"required_actions"`
	Preview         PreviewV1                  `json:"preview"`
	Observations    []ParticipantObservationV1 `json:"observations"`
}

type DecisionV1 struct {
	ActionID string           `json:"action_id"`
	Choice   DecisionChoiceV1 `json:"choice"`
}

type ApplyRequestV1 struct {
	RequestVersion int              `json:"request_version"`
	Prepare        PrepareRequestV1 `json:"prepare"`
	SubjectSchema  int              `json:"subject_schema,omitempty"`
	SubjectDigest  string           `json:"subject_digest"`
	Decisions      []DecisionV1     `json:"decisions"`
}

type EvidenceRefV1 struct {
	EvidenceVersion int               `json:"evidence_version"`
	ID              string            `json:"id"`
	Kind            string            `json:"kind"`
	SHA256          string            `json:"sha256"`
	ObservedAt      time.Time         `json:"observed_at"`
	CallerContext   map[string]string `json:"caller_context,omitempty"`
}

type ApplyResultV1 struct {
	ResultVersion int            `json:"result_version"`
	SubjectSchema int            `json:"subject_schema"`
	Outcome       string         `json:"outcome"`
	ReasonCode    string         `json:"reason_code,omitempty"`
	Hints         []ResultHintV1 `json:"hints,omitempty"`
	// FailureDetail is non-contract diagnostic prose for CLI stderr. It is
	// deliberately excluded from the versioned JSON DTO.
	FailureDetail string `json:"-"`
	// SubjectDigest is the pre-mutation subject that this Apply request was
	// authorized against, not a post-mutation Prepare snapshot.
	SubjectDigest string `json:"subject_digest"`
	PlanDigest    string `json:"plan_digest"`
	TrustDigest   string `json:"trust_digest"`
	// SemanticDigest is a deprecated compatibility alias of TrustDigest.
	SemanticDigest    string                     `json:"semantic_digest"`
	Backend           string                     `json:"backend"`
	Profile           string                     `json:"profile"`
	Disposition       MutationDispositionV1      `json:"disposition"`
	BindingGeneration string                     `json:"binding_generation,omitempty"`
	Roster            RosterDriftV1              `json:"roster"`
	Observations      []ParticipantObservationV1 `json:"observations"`
	Commands          []CommandV1                `json:"commands,omitempty"`
	FollowUps         []RequiredActionV1         `json:"follow_ups,omitempty"`
	Evidence          []EvidenceRefV1            `json:"evidence,omitempty"`
	CallerContext     map[string]string          `json:"caller_context,omitempty"`
}

type CompatibilityV1 struct {
	ContractSemver string   `json:"contract_semver"`
	IntentVersions []int    `json:"intent_versions"`
	ResultVersions []int    `json:"result_versions"`
	Features       []string `json:"features"`
}

type RequirementV1 struct {
	ContractSemver string   `json:"contract_semver"`
	IntentVersion  int      `json:"intent_version"`
	ResultVersion  int      `json:"result_version"`
	Features       []string `json:"features"`
}

type NegotiatedV1 struct {
	ContractSemver string   `json:"contract_semver"`
	IntentVersion  int      `json:"intent_version"`
	ResultVersion  int      `json:"result_version"`
	Features       []string `json:"features"`
}

const (
	FeatureBaseRoot           = "base_root"
	FeatureOnLive             = "on_live"
	FeatureWrapper            = "wrapper"
	FeaturePlacement          = "placement"
	FeatureInitialInput       = "initial_input"
	FeatureCallerContext      = "caller_context"
	FeatureExecutableIdentity = "executable_identity"
	FeatureAMQExecutable      = "amq_executable"
	FeatureAgyAdapter         = "agy_adapter_v1"
	FeatureSeatStatusWarning  = "seat_status_warning_v1"
)
