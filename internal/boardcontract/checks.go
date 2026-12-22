package boardcontract

import "time"

// GitHubStatusContext is one CheckRun or StatusContext node from GitHub's
// statusCheckRollup GraphQL query.
type GitHubStatusContext struct {
	IsRequired                   *bool
	Name, DetailsURL, Conclusion string
	Context, TargetURL, State    string
	StartedAt, CreatedAt         time.Time
	DatabaseID                   int64
	CheckSuite                   struct {
		App         struct{ Slug string }
		WorkflowRun struct{ Workflow struct{ ID string } }
	}
}

// Supersedes reports whether c replaces an earlier run of the same check or
// status context on the same commit. A workflow and an external publisher can
// use the same check name on the same commit.
func (c GitHubStatusContext) Supersedes(old GitHubStatusContext) bool {
	if c.Context != "" {
		return c.Context == old.Context && c.CreatedAt.After(old.CreatedAt)
	}
	if c.Name == "" || c.Name != old.Name || c.CheckSuite != old.CheckSuite {
		return false
	}
	if !c.StartedAt.IsZero() && !old.StartedAt.IsZero() && !c.StartedAt.Equal(old.StartedAt) {
		return c.StartedAt.After(old.StartedAt)
	}
	return c.DatabaseID > 0 && old.DatabaseID > 0 && c.DatabaseID > old.DatabaseID
}
