// Package gate decides one-way tool calls from action facts and policy. It
// performs no I/O, writes no approval state, and makes no owner decision.
package gate

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	Allow = "allow"
	Ask   = "ask"
	Deny  = "deny"
)

// Rule augments the built-in rules. It can ask, but never create an exemption.
type Rule struct {
	Tool          string `json:"tool"`
	CommandPrefix string `json:"command_prefix,omitempty"`
	Effect        string `json:"effect"`
}

// Policy lives under one_way_actions in root config. A missing policy is off.
type Policy struct {
	Enabled                        bool     `json:"enabled"`
	RequireSubagentModel           bool     `json:"require_subagent_model,omitempty"`
	RequireRecursiveDeleteApproval bool     `json:"require_recursive_delete_approval,omitempty"`
	ApprovalTTLSeconds             int64    `json:"approval_ttl_seconds,omitempty"`
	UseDefaultRules                *bool    `json:"use_default_rules,omitempty"`
	Rules                          []Rule   `json:"rules,omitempty"`
	OwnedPushURLs                  []string `json:"owned_push_urls,omitempty"`
	ProtectedBranches              []string `json:"protected_branches,omitempty"`
}

// PushTarget is the remote and branch selected by Git for a bare push.
type PushTarget struct {
	Remote string `json:"remote,omitempty"`
	Branch string `json:"branch,omitempty"`
}

type CheckoutKind string

const (
	CheckoutUnknown CheckoutKind = "unknown"
	CheckoutPrimary CheckoutKind = "primary"
	CheckoutLinked  CheckoutKind = "linked"
)

type SeatPresence string

const (
	SeatsUnknown SeatPresence = "unknown"
	SeatsPresent SeatPresence = "present"
	SeatsAbsent  SeatPresence = "absent"
)

// Repository contains verified repository and working-directory facts discovered by the adapter.
type Repository struct {
	Worktree            string              `json:"worktree,omitempty"`
	ResolvedWorktree    string              `json:"resolved_worktree,omitempty"`
	CommonDir           string              `json:"common_dir,omitempty"`
	GitIdentityResolved bool                `json:"git_identity_resolved,omitempty"`
	NotGitRepository    bool                `json:"not_git_repository,omitempty"`
	Remotes             map[string]string   `json:"remotes,omitempty"`
	PushRemotes         map[string][]string `json:"push_remotes,omitempty"`
	DefaultBranches     map[string]string   `json:"default_branches,omitempty"`
	RemotePushRefs      map[string]bool     `json:"remote_push_refs,omitempty"`
	PushTarget          PushTarget          `json:"push_target,omitempty"`
	CurrentBranch       string              `json:"current_branch,omitempty"`
	Tags                map[string]bool     `json:"tags,omitempty"`
	TagsComplete        bool                `json:"tags_complete,omitempty"`
	// BranchWorktrees is empty for non-push calls, keeping unrelated worktree
	// changes out of those calls' approval fingerprints.
	BranchWorktrees         map[string][]string `json:"branch_worktrees,omitempty"`
	BranchWorktreesComplete bool                `json:"branch_worktrees_complete,omitempty"`
}

// ResolvedDirectory preserves both bash's logical path and the filesystem's
// physical path. Either one can select a different directory when symlinks and
// .. are combined.
type ResolvedDirectory struct {
	Logical  string `json:"logical,omitempty"`
	Physical string `json:"physical,omitempty"`
}

// Facts is one call from a harness, independent of callbacks or persistence.
type Facts struct {
	Session                     string
	Harness                     string
	Cwd                         string
	OwnerChannel                string
	ToolName                    string
	ToolInput                   json.RawMessage
	Repository                  Repository
	Checkout                    CheckoutKind
	Seats                       SeatPresence
	PullRequestTarget           string
	PullRequestRepo             string
	PullRequestHead             string
	ResolvedDirectories         map[string]ResolvedDirectory
	DirectoryResolutionComplete bool

	// directoryChain caches DirectoryChainTrusted for one Decide call.
	directoryChain int8
}

// PullRequestMerge identifies the owner-visible target and head enforced by
// GitHub's --match-head-commit flag.
type PullRequestMerge struct {
	Target      string `json:"target,omitempty"`
	Repo        string `json:"repo,omitempty"`
	Head        string `json:"head"`
	DisableAuto bool   `json:"disable_auto,omitempty"`
}

// Result explains why a call is allowed, asked, or denied.
type Result struct {
	Decision string `json:"decision"`
	// NoOwnerApproval marks a local policy refusal that must not become an owner ask.
	NoOwnerApproval      bool              `json:"-"`
	Action               string            `json:"action,omitempty"`
	Target               string            `json:"target,omitempty"`
	Reason               string            `json:"reason,omitempty"`
	DisplayInput         string            `json:"display_input,omitempty"`
	Detail               string            `json:"detail,omitempty"`
	PullRequest          *PullRequestMerge `json:"-"`
	PullRequestHeadError string            `json:"-"`
}

// Normalize validates configuration without reading or changing its source.
func (p Policy) Normalize() (Policy, error) {
	if p.ApprovalTTLSeconds < 0 || p.ApprovalTTLSeconds > (1<<63-1)/int64(time.Second) {
		return Policy{}, errors.New("approval TTL must be a supported nonnegative number of seconds")
	}
	if p.ApprovalTTLSeconds == 0 {
		p.ApprovalTTLSeconds = 3600
	}
	if len(p.Rules) > 256 || len(p.OwnedPushURLs) > 64 || len(p.ProtectedBranches) > 64 {
		return Policy{}, errors.New("too many one-way action rules")
	}
	for _, rule := range p.Rules {
		if rule.Effect != Ask {
			return Policy{}, fmt.Errorf("rule effect must be %q", Ask)
		}
		if rule.Tool == "" || len(rule.Tool) > 160 || strings.ContainsAny(rule.Tool, "\x00\r\n") {
			return Policy{}, errors.New("rule tool is empty, too long, or contains a control character")
		}
		if rule.CommandPrefix != "" {
			if !strings.EqualFold(rule.Tool, "bash") || len(rule.CommandPrefix) > 512 || strings.ContainsAny(rule.CommandPrefix, "\x00\r\n") || strings.TrimSpace(rule.CommandPrefix) != rule.CommandPrefix {
				return Policy{}, errors.New("command_prefix requires Bash and trimmed text without controls")
			}
		}
	}
	for _, value := range append(append([]string{}, p.OwnedPushURLs...), p.ProtectedBranches...) {
		if value == "" || strings.TrimSpace(value) != value || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return Policy{}, errors.New("owned URL or protected branch is invalid")
		}
	}
	return p, nil
}

func (p Policy) defaultsEnabled() bool {
	return p.UseDefaultRules == nil || *p.UseDefaultRules
}

// Decide classifies a call and applies only owner-channel availability. It
// never treats an agent message as evidence of owner approval.
func Decide(policy Policy, facts Facts) (Result, error) {
	if _, err := policy.Normalize(); err != nil {
		return Result{Decision: Deny, Reason: err.Error()}, nil
	}
	if !policy.Enabled {
		return Result{Decision: Allow}, nil
	}
	if policy.RequireSubagentModel && missingSubagentModel(facts) {
		return Result{Decision: Deny, Action: "subagent_model_required", Target: facts.ToolName,
			Reason: "name a model for this subagent (model field)", NoOwnerApproval: true}, nil
	}
	if DirectoryChainTrusted(facts) {
		facts.directoryChain = 1
	} else {
		facts.directoryChain = -1
	}
	match, err := classify(policy, facts)
	if err != nil {
		return Result{Decision: Deny, Action: "invalid_tool_input", Target: facts.ToolName, Reason: err.Error()}, nil
	}
	if match.action == "" {
		return Result{Decision: Allow}, nil
	}
	detail := actionDetail(match.action, facts.ToolInput)
	if match.detail != "" {
		detail += "; " + match.detail
	}
	result := Result{Decision: Ask, Action: match.action, Target: Redact(match.target), Reason: "one-way action requires owner approval: " + detail, DisplayInput: DisplayToolInput(facts.ToolInput), Detail: Redact(match.detail)}
	if match.pullRequestMerges > 0 {
		unverified := slices.Contains(strings.Split(match.action, ","), "unverified_shell")
		if match.pullRequestMerges != 1 || match.pullRequest == nil || unverified ||
			!match.pullRequest.DisableAuto && !ValidPullRequestHead(match.pullRequest.Head) {
			result.Decision = Deny
			result.Reason = "gh pr merge requires one checked command with no redirections, a literal PR URL or PR number with literal HOST/OWNER/REPO, and exactly one --match-head-commit with a 40-character lowercase commit SHA; retry with the PR's current head"
			result.PullRequestHeadError = result.Reason
			return result, nil
		}
		result.PullRequest = match.pullRequest
	}
	switch facts.OwnerChannel {
	case "terminal", "buzz":
		return result, nil
	default:
		result.Decision = Deny
		result.Reason = "one-way action requires an owner channel: " + detail
		return result, nil
	}
}

func missingSubagentModel(facts Facts) bool {
	if facts.Harness != "claude" || (facts.ToolName != "Agent" && facts.ToolName != "Task") {
		return false
	}
	// Exact keys, as Claude reads them. A struct decode would also accept "Model".
	var input map[string]json.RawMessage
	if err := json.Unmarshal(facts.ToolInput, &input); err != nil {
		return true
	}
	var model, subagentType string
	if json.Unmarshal(input["subagent_type"], &subagentType) == nil && subagentType == "fork" {
		return false
	}
	return json.Unmarshal(input["model"], &model) != nil || strings.TrimSpace(model) == ""
}

type match struct {
	action, target, detail string
	pullRequest            *PullRequestMerge
	pullRequestMerges      int
}

func actionDetail(action string, input json.RawMessage) string {
	var fields struct {
		Command      string   `json:"command"`
		Path         string   `json:"path"`
		Paths        []string `json:"paths"`
		FilePath     string   `json:"file_path"`
		NotebookPath string   `json:"notebook_path"`
	}
	_ = json.Unmarshal(input, &fields)
	detail := fields.Command
	if detail == "" {
		detail = fields.Path
	}
	if detail == "" {
		detail = fields.FilePath
	}
	if detail == "" {
		detail = fields.NotebookPath
	}
	if detail == "" {
		detail = strings.Join(fields.Paths, ", ")
	}
	if detail == "" {
		return action
	}
	detail = Redact(detail)
	short := []rune(detail)
	if len(short) > 240 {
		detail = string(short[:240]) + "..."
	}
	return fmt.Sprintf("%s (%q)", action, detail)
}

func appendUnique(values []string, value string) []string {
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
