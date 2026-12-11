package board

import "time"

// CommitChecks is the retained CI projection for one repository commit.
// It is source evidence, not a task identity. Consumers must join its
// repository and full SHA explicitly.
type CommitChecks struct {
	Repository string     `json:"repository"`
	SHA        string     `json:"sha"`
	Verdict    string     `json:"verdict"`
	Truncated  bool       `json:"truncated,omitempty"`
	Runs       []CheckRun `json:"runs"`
}

// CheckRun is the native identity needed to distinguish a rerun from a
// different check with the same display name. Status contexts have no native
// check-run ID and retain their context and creation time instead.
type CheckRun struct {
	ID         int64     `json:"id,omitempty"`
	Name       string    `json:"name,omitempty"`
	Context    string    `json:"context,omitempty"`
	Conclusion string    `json:"conclusion,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	CreatedAt  time.Time `json:"created_at,omitzero"`
	Workflow   string    `json:"workflow,omitempty"`
	App        string    `json:"app,omitempty"`
}
