package dispatch

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

// ReadLandingChecks reads required contexts and their commit in the same GitHub snapshot.
func ReadLandingChecks(run func([]string) ([]byte, error), pr DispatchPR) error {
	const query = `query($owner:String!, $repo:String!, $n:Int!) {
      repository(owner:$owner,name:$repo) {
        defaultBranchRef { name }
        pullRequest(number:$n) { state headRefOid baseRefName mergeStateStatus isDraft
          commits(last:1) { nodes { commit { oid statusCheckRollup { contexts(first:100) {
            totalCount pageInfo { hasNextPage } nodes {
              ... on CheckRun { isRequired(pullRequestNumber:$n) name conclusion startedAt databaseId checkSuite { app { slug } workflowRun { workflow { id } } } }
              ... on StatusContext { isRequired(pullRequestNumber:$n) context state createdAt }
            }
          } } } } }
        }
      }
    }`
	owner, repo, _ := strings.Cut(pr.Repo, "/")
	raw, err := run([]string{"gh", "api", "graphql", "-f", "query=" + query, "-f", "owner=" + owner, "-f", "repo=" + repo, "-F", "n=" + strconv.Itoa(pr.Number)})
	if err != nil {
		return err
	}
	var response struct {
		Errors []json.RawMessage
		Data   struct {
			Repository struct {
				DefaultBranchRef struct{ Name string }
				PullRequest      struct {
					State, HeadRefOid, BaseRefName, MergeStateStatus string
					IsDraft                                          bool
					Commits                                          struct {
						Nodes []struct {
							Commit struct {
								OID               string
								StatusCheckRollup *struct {
									Contexts struct {
										TotalCount int
										PageInfo   struct{ HasNextPage bool }
										Nodes      []boardcontract.GitHubStatusContext
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if err = json.Unmarshal(raw, &response); err != nil {
		return err
	}
	repoState := response.Data.Repository
	p := repoState.PullRequest
	if len(response.Errors) > 0 || p.IsDraft || p.State != pr.State || p.HeadRefOid != pr.Head || pr.Base == "" || p.BaseRefName != pr.Base || pr.Base != repoState.DefaultBranchRef.Name || len(p.Commits.Nodes) != 1 || p.Commits.Nodes[0].Commit.OID != pr.Head {
		return fmt.Errorf("cannot verify the pull request on the default branch at %s", pr.Head)
	}
	// A confirmed merge needs no new merge permission. GitHub can stop
	// reporting merge readiness and required contexts once the PR is closed.
	if pr.State == "MERGED" {
		return nil
	}
	if pr.State != "OPEN" {
		return fmt.Errorf("cannot land a pull request in state %s", pr.State)
	}
	// Missing required contexts can block the PR before a check run even exists.
	switch p.MergeStateStatus {
	case "CLEAN", "UNSTABLE", "HAS_HOOKS":
	default:
		return fmt.Errorf("GitHub merge state %q does not establish readiness", p.MergeStateStatus)
	}
	rollup := p.Commits.Nodes[0].Commit.StatusCheckRollup
	if rollup == nil {
		return fmt.Errorf("missing status check rollup")
	}
	contexts := rollup.Contexts
	if contexts.TotalCount != len(contexts.Nodes) || contexts.PageInfo.HasNextPage || len(contexts.Nodes) == 0 {
		return fmt.Errorf("required check evidence is missing or incomplete")
	}
	for _, c := range contexts.Nodes {
		if c.IsRequired == nil {
			return fmt.Errorf("unreadable required check evidence")
		}
		if !*c.IsRequired || slices.ContainsFunc(contexts.Nodes, func(n boardcontract.GitHubStatusContext) bool {
			return n.IsRequired != nil && *n.IsRequired && n.Supersedes(c)
		}) {
			continue
		}
		name, state := c.Name, c.Conclusion
		if c.Context != "" {
			name, state = c.Context, c.State
		}
		if name == "" || state != "SUCCESS" {
			return fmt.Errorf("required check %q is %q on %s", name, state, pr.Head)
		}
	}
	return nil
}
