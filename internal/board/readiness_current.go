package board

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// ConfirmPRHeadOpen reads current forge evidence for one notification that is
// about to be delivered. Callers cache successful delivery in their incident
// ledger, so this adds no source reads to quiet or already-delivered passes.
func ConfirmPRHeadOpen(ctx context.Context, env Env, repo string, number int, head string) bool {
	if !boardcontract.IsRepoSlug(repo) || number <= 0 || !format.IsValidCommitOID(head) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, SourceTimeout)
	defer cancel()
	raw, err := env.Run.Run(ctx, env.Dir, []string{"gh", "pr", "view", strconv.Itoa(number), "--repo", repo, "--json", "state,headRefOid"})
	if err != nil {
		return false
	}
	var pr struct {
		State      string `json:"state"`
		HeadRefOID string `json:"headRefOid"`
	}
	return json.Unmarshal(raw, &pr) == nil && pr.State == "OPEN" && format.CommitIDsEqual(pr.HeadRefOID, head)
}
