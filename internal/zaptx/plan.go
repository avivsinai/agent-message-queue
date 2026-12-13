package zaptx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/format"
)

const (
	PlanVersion = 1
	planAbsent  = "absent"
)

// Plan is the durable, prepared installation program. Fields are declared in
// JSON key order: encoding/json preserves struct declaration order.
// Activation verifies every identity and makes no placement decisions.
type Plan struct {
	Digest    string         `json:"digest"`
	Entries   []PlanEntry    `json:"entries"`
	Epoch     uint64         `json:"epoch"`
	Nonce     string         `json:"nonce"`
	Tx        string         `json:"tx"`
	Version   int            `json:"version"`
	Worktrees []PlanWorktree `json:"worktrees"`
}

// PlanEntry describes one queue file or directory. Op is keep, place, or
// delete. Prior and Final are content digests, or "absent" when that side of
// the tuple does not exist.
type PlanEntry struct {
	Displaced string `json:"displaced"`
	Final     string `json:"final"`
	Op        string `json:"op"`
	Prior     string `json:"prior"`
	Stage     string `json:"stage"`
	Target    string `json:"target"`
}

// PlanWorktree records parked and incoming Git administrations and the exact
// content, index and ref identities needed to resume a partially applied move.
type PlanWorktree struct {
	AdminDir           string `json:"admin_dir"`
	Branch             string `json:"branch"`
	BranchOld          string `json:"branch_old"`
	CommonDir          string `json:"common_dir"`
	Displaced          string `json:"displaced"`
	FinalAdminDir      string `json:"final_admin_dir"`
	FinalCommonDir     string `json:"final_common_dir"`
	FinalContentDigest string `json:"final_content_digest"`
	FinalIndexDigest   string `json:"final_index_digest"`
	Head               string `json:"head"`
	PriorContentDigest string `json:"prior_content_digest"`
	PriorIndexDigest   string `json:"prior_index_digest"`
	Stage              string `json:"stage"`
	Target             string `json:"target"`
}

// MarshalPlan returns the one canonical representation shared by the writer
// and reader. The prepared journal's plan hash covers exactly these bytes.
func MarshalPlan(p Plan) ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return json.Marshal(p)
}

// DecodePlan accepts only the canonical representation of one valid plan.
func DecodePlan(data []byte) (Plan, error) {
	var p Plan
	if format.RejectDuplicateJSONKeysFold(data, "") != nil || json.Unmarshal(data, &p) != nil {
		return Plan{}, errors.New("PLAN_MISMATCH: invalid plan encoding")
	}
	canonical, err := MarshalPlan(p)
	if err != nil || !bytes.Equal(data, canonical) {
		return Plan{}, errors.New("PLAN_MISMATCH: plan is not canonical JSON")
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

// Validate checks the plan envelope, operation paths and target ordering.
func (p Plan) Validate() error {
	if p.Version != PlanVersion || !ValidTx(p.Tx) || !hexID(p.Digest, 64) || !hexID(p.Nonce, 32) || p.Epoch == 0 || p.Entries == nil || p.Worktrees == nil {
		return errors.New("PLAN_MISMATCH: invalid plan envelope")
	}
	previous := ""
	for i, entry := range p.Entries {
		if entry.Target == "" || i > 0 && entry.Target <= previous {
			return fmt.Errorf("PLAN_MISMATCH: entries are not ordered by unique target")
		}
		switch entry.Op {
		case "keep":
			if entry.Stage != "" || entry.Displaced != "" || entry.Prior != entry.Final || entry.Prior == planAbsent {
				return errors.New("PLAN_MISMATCH: keep requires one unchanged identity and no staging paths")
			}
		case "place":
			if entry.Stage == "" || entry.Final == planAbsent || entry.Prior == planAbsent && entry.Displaced != "" || entry.Prior != planAbsent && entry.Displaced == "" {
				return errors.New("PLAN_MISMATCH: place staging and displacement do not match prior identity")
			}
		case "delete":
			if entry.Stage != "" || entry.Displaced == "" || entry.Prior == planAbsent || entry.Final != planAbsent {
				return errors.New("PLAN_MISMATCH: delete requires displaced bytes and absent final identity")
			}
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
