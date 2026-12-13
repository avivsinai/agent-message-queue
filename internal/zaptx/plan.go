package zaptx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const PlanVersion = 1

// Plan is the durable, prepared installation program. Activation verifies
// every identity in it and makes no new content or placement decisions.
type Plan struct {
	Version   int            `json:"version"`
	Tx        string         `json:"tx"`
	Digest    string         `json:"digest"`
	Nonce     string         `json:"nonce"`
	Epoch     uint64         `json:"epoch"`
	Entries   []PlanEntry    `json:"entries"`
	Worktrees []PlanWorktree `json:"worktrees"`
}

// PlanEntry describes one queue file or directory. Op is keep, place, or
// delete. Prior and Final are content digests, or "absent" when that side of
// the tuple does not exist.
type PlanEntry struct {
	Op        string `json:"op"`
	Target    string `json:"target"`
	Stage     string `json:"stage"`
	Displaced string `json:"displaced"`
	Prior     string `json:"prior"`
	Final     string `json:"final"`
}

// PlanWorktree records both Git administrations and the exact content,
// index and ref identities needed to resume a partially applied move.
type PlanWorktree struct {
	Target             string `json:"target"`
	Stage              string `json:"stage"`
	Displaced          string `json:"displaced"`
	CommonDir          string `json:"common_dir"`
	AdminDir           string `json:"admin_dir"`
	DisplacedAdminDir  string `json:"displaced_admin_dir"`
	Branch             string `json:"branch"`
	BranchOld          string `json:"branch_old"`
	Head               string `json:"head"`
	PriorContentDigest string `json:"prior_content_digest"`
	PriorIndexDigest   string `json:"prior_index_digest"`
	FinalContentDigest string `json:"final_content_digest"`
	FinalIndexDigest   string `json:"final_index_digest"`
}

// DecodePlan accepts only the canonical representation of one valid plan.
func DecodePlan(data []byte) (Plan, error) {
	var p Plan
	if format.RejectDuplicateJSONKeysFold(data, "") != nil || json.Unmarshal(data, &p) != nil {
		return Plan{}, errors.New("PLAN_MISMATCH: invalid plan encoding")
	}
	canonical, err := json.Marshal(p)
	if err != nil || !bytes.Equal(data, canonical) {
		return Plan{}, errors.New("PLAN_MISMATCH: plan is not canonical JSON")
	}
	if err := p.Validate(); err != nil {
		return Plan{}, err
	}
	return p, nil
}

// ReadPlan reads one bounded canonical plan from the prepared control file.
func ReadPlan(r io.Reader, limit int64) (Plan, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || int64(len(data)) > limit {
		return Plan{}, errors.New("PLAN_MISMATCH: cannot read plan")
	}
	return DecodePlan(data)
}

// Validate checks the plan envelope and target ordering. Operation-specific
// path and identity validation belongs to the installer that owns those paths.
func (p Plan) Validate() error {
	if p.Version != PlanVersion || !ValidTx(p.Tx) || !hexID(p.Digest, 64) || !hexID(p.Nonce, 32) || p.Epoch == 0 {
		return errors.New("PLAN_MISMATCH: invalid plan envelope")
	}
	previous := ""
	for i, entry := range p.Entries {
		if entry.Target == "" || i > 0 && entry.Target <= previous {
			return fmt.Errorf("PLAN_MISMATCH: entries are not ordered by unique target")
		}
		switch entry.Op {
		case "keep", "place", "delete":
		default:
			return fmt.Errorf("PLAN_MISMATCH: invalid entry operation")
		}
		previous = entry.Target
	}
	previous = ""
	for i, worktree := range p.Worktrees {
		if worktree.Target == "" || i > 0 && worktree.Target <= previous {
			return fmt.Errorf("PLAN_MISMATCH: worktrees are not ordered by unique target")
		}
		previous = worktree.Target
	}
	return nil
}
