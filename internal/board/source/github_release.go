package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

const (
	githubReleaseGitCallBudget            = 100
	releaseReasonDefaultBranchUnavailable = "default_branch_unavailable"
	releaseReasonGitBudgetExhausted       = "release_check_budget_exhausted"
	releaseReasonLocalHistoryUnavailable  = "local_history_unavailable"
	releaseReasonMergeCommitUnavailable   = "merge_commit_unavailable"
	releaseReasonMergeTimeUnavailable     = "merge_time_unavailable"
	releaseReasonNoContainingRelease      = "no_containing_release"
	releaseReasonNonDefaultBranch         = "non_default_branch"
	releaseReasonPageIncomplete           = "release_page_incomplete"
	releaseReasonReleaseHistoryUnreadable = "release_history_unavailable"
)

type ghReleaseConnection struct {
	PageInfo struct {
		HasNextPage bool `json:"hasNextPage"`
	} `json:"pageInfo"`
	Nodes []ghRelease `json:"nodes"`
}

type ghRelease struct {
	TagName      string `json:"tagName"`
	PublishedAt  string `json:"publishedAt"`
	IsDraft      bool   `json:"isDraft"`
	IsPrerelease bool   `json:"isPrerelease"`
	TagCommit    struct {
		OID string `json:"oid"`
	} `json:"tagCommit"`
}

// ghReleaseEvidence is derived inside the cached GitHub document. It is not
// a GitHub field; its private prefix keeps it distinct on the next fresh read.
type ghReleaseEvidence struct {
	ReleasedAt string `json:"releasedAt,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

type githubPublishedRelease struct {
	tag    string
	target string
	at     time.Time
}

type githubReleaseIdentity struct {
	number   int
	merge    string
	mergedAt time.Time
	base     string
}

var githubCommitOID = regexp.MustCompile(`^[0-9a-fA-F]{40}(?:[0-9a-fA-F]{24})?$`)

// githubAttachReleaseEvidence adds local, read-only release attribution to
// the response before it is cached. Cache hits therefore rebuild the same
// evidence without running Git or another GitHub query.
func githubAttachReleaseEvidence(ctx context.Context, env board.Env, repos []string, localRepo string, previous, resp []byte) []byte {
	var top map[string]json.RawMessage
	if json.Unmarshal(resp, &top) != nil {
		return resp
	}
	var data map[string]json.RawMessage
	if raw, ok := top["data"]; !ok || json.Unmarshal(raw, &data) != nil {
		return resp
	}
	previousData := githubResponseData(previous)
	budget := githubReleaseGitCallBudget
	shallow := githubShallowCheck(ctx, env, localRepo, &budget)
	for i, slug := range repos {
		alias := "r" + fmt.Sprint(i)
		raw, ok := data[alias]
		if !ok {
			continue
		}
		var repo ghRepo
		if json.Unmarshal(raw, &repo) != nil || repo.Releases == nil || len(repo.Merged.Nodes) == 0 {
			continue
		}
		proven := githubProvenReleaseEvidence(previousData[alias])
		evidence := githubRepoReleaseEvidence(ctx, env, slug == localRepo, repo, proven, shallow, &budget)
		updated, err := githubAttachRepoReleaseEvidence(raw, evidence)
		if err == nil {
			data[alias] = updated
		}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return resp
	}
	top["data"] = raw
	out, err := json.Marshal(top)
	if err != nil {
		return resp
	}
	return out
}

func githubResponseData(raw []byte) map[string]json.RawMessage {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	var data map[string]json.RawMessage
	if raw, ok := top["data"]; !ok || json.Unmarshal(raw, &data) != nil {
		return nil
	}
	return data
}

// githubProvenReleaseEvidence reuses only positive attributions. Unknown and
// negative results are deliberately absent so a fresh fetch reevaluates them.
func githubProvenReleaseEvidence(raw json.RawMessage) map[githubReleaseIdentity]time.Time {
	proven := map[githubReleaseIdentity]time.Time{}
	var repo ghRepo
	if json.Unmarshal(raw, &repo) != nil {
		return proven
	}
	for _, pr := range repo.Merged.Nodes {
		if pr.Release == nil || pr.Release.Reason != "" || pr.Release.ReleasedAt == "" || !githubCommitOID.MatchString(pr.MergeCommit.OID) {
			continue
		}
		mergedAt, mergeErr := time.Parse(time.RFC3339Nano, pr.MergedAt)
		releasedAt, releaseErr := time.Parse(time.RFC3339Nano, pr.Release.ReleasedAt)
		if mergeErr != nil || releaseErr != nil || mergedAt.IsZero() || !releasedAt.After(mergedAt) {
			continue
		}
		key := githubReleaseIdentity{number: pr.Number, merge: pr.MergeCommit.OID, mergedAt: mergedAt, base: pr.BaseRefName}
		proven[key] = releasedAt.UTC()
	}
	return proven
}

// githubShallowCheck runs lazily and at most once per fresh fetch. Any
// unreadable or unexpected answer fails closed as unusable local history.
func githubShallowCheck(ctx context.Context, env board.Env, localRepo string, budget *int) func() bool {
	var once sync.Once
	var shallow bool
	return func() bool {
		once.Do(func() {
			if localRepo == "" || *budget <= 0 {
				shallow = true
				return
			}
			*budget = *budget - 1
			out, err := env.Run.Run(ctx, env.Dir, []string{"git", "rev-parse", "--is-shallow-repository"})
			shallow = err != nil || strings.TrimSpace(string(out)) != "false"
		})
		return shallow
	}
}

// githubAttachRepoReleaseEvidence preserves every GitHub response field and
// adds only the derived per-PR object. A typed re-marshal would drop fields
// that the mapper does not consume but another cached-read path may need.
func githubAttachRepoReleaseEvidence(raw json.RawMessage, evidence []ghReleaseEvidence) (json.RawMessage, error) {
	if len(evidence) == 0 {
		return raw, nil
	}
	var repo map[string]json.RawMessage
	if err := json.Unmarshal(raw, &repo); err != nil {
		return nil, err
	}
	var merged map[string]json.RawMessage
	if err := json.Unmarshal(repo["merged"], &merged); err != nil {
		return nil, err
	}
	var nodes []json.RawMessage
	if err := json.Unmarshal(merged["nodes"], &nodes); err != nil {
		return nil, err
	}
	if len(nodes) != len(evidence) {
		return nil, fmt.Errorf("merged release evidence has %d rows for %d nodes", len(evidence), len(nodes))
	}
	for i, node := range nodes {
		var pr map[string]json.RawMessage
		if err := json.Unmarshal(node, &pr); err != nil {
			return nil, err
		}
		encoded, err := json.Marshal(evidence[i])
		if err != nil {
			return nil, err
		}
		pr["amqRelease"] = encoded
		nodes[i], err = json.Marshal(pr)
		if err != nil {
			return nil, err
		}
	}
	var err error
	merged["nodes"], err = json.Marshal(nodes)
	if err != nil {
		return nil, err
	}
	repo["merged"], err = json.Marshal(merged)
	if err != nil {
		return nil, err
	}
	return json.Marshal(repo)
}

func githubRepoReleaseEvidence(ctx context.Context, env board.Env, local bool, repo ghRepo, proven map[githubReleaseIdentity]time.Time, shallow func() bool, budget *int) []ghReleaseEvidence {
	releases, oldest, releasesOK := githubPublishedReleases(repo.Releases.Nodes)
	type ancestryKey struct{ merge, target string }
	type ancestryResult struct {
		contains bool
		err      error
	}
	ancestry := map[ancestryKey]ancestryResult{}
	out := make([]ghReleaseEvidence, len(repo.Merged.Nodes))
	for i, pr := range repo.Merged.Nodes {
		switch {
		case repo.DefaultBranchRef == nil || repo.DefaultBranchRef.Name == "":
			out[i].Reason = releaseReasonDefaultBranchUnavailable
			continue
		case pr.BaseRefName != repo.DefaultBranchRef.Name:
			out[i].Reason = releaseReasonNonDefaultBranch
			continue
		}
		mergedAt, err := time.Parse(time.RFC3339Nano, pr.MergedAt)
		switch {
		case err != nil || mergedAt.IsZero():
			out[i].Reason = releaseReasonMergeTimeUnavailable
			continue
		case !githubCommitOID.MatchString(pr.MergeCommit.OID):
			out[i].Reason = releaseReasonMergeCommitUnavailable
			continue
		}
		identity := githubReleaseIdentity{number: pr.Number, merge: pr.MergeCommit.OID, mergedAt: mergedAt, base: pr.BaseRefName}
		if releasedAt, ok := proven[identity]; ok {
			out[i].ReleasedAt = releasedAt.Format(time.RFC3339Nano)
			continue
		}
		switch {
		case !local:
			out[i].Reason = releaseReasonLocalHistoryUnavailable
			continue
		case shallow():
			out[i].Reason = releaseReasonLocalHistoryUnavailable
			continue
		case !releasesOK:
			out[i].Reason = releaseReasonReleaseHistoryUnreadable
			continue
		case repo.Releases.PageInfo.HasNextPage && (oldest.IsZero() || !mergedAt.After(oldest)):
			out[i].Reason = releaseReasonPageIncomplete
			continue
		}
		for _, release := range releases {
			if !release.at.After(mergedAt) {
				continue
			}
			if !githubCommitOID.MatchString(release.target) {
				out[i].Reason = releaseReasonReleaseHistoryUnreadable
				break
			}
			key := ancestryKey{merge: pr.MergeCommit.OID, target: release.target}
			result, ok := ancestry[key]
			if !ok {
				if *budget <= 0 {
					out[i].Reason = releaseReasonGitBudgetExhausted
					break
				}
				*budget = *budget - 1
				result.contains, result.err = githubReleaseContains(ctx, env, key.merge, key.target)
				ancestry[key] = result
			}
			if result.err != nil {
				out[i].Reason = releaseReasonLocalHistoryUnavailable
				break
			}
			if result.contains {
				out[i].ReleasedAt = release.at.UTC().Format(time.RFC3339Nano)
				break
			}
		}
		if out[i].ReleasedAt == "" && out[i].Reason == "" {
			out[i].Reason = releaseReasonNoContainingRelease
		}
	}
	return out
}

// githubPublishedReleases returns publication order, not GraphQL connection
// order. Drafts, prereleases, and unpublished nodes are not releases for this
// attribution. A malformed published timestamp makes the whole set unusable.
func githubPublishedReleases(nodes []ghRelease) (releases []githubPublishedRelease, oldest time.Time, ok bool) {
	for _, node := range nodes {
		if node.IsDraft || node.IsPrerelease || node.PublishedAt == "" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, node.PublishedAt)
		if err != nil || at.IsZero() {
			return nil, time.Time{}, false
		}
		at = at.UTC()
		releases = append(releases, githubPublishedRelease{tag: node.TagName, target: node.TagCommit.OID, at: at})
		if oldest.IsZero() || at.Before(oldest) {
			oldest = at
		}
	}
	sort.Slice(releases, func(i, j int) bool {
		if !releases[i].at.Equal(releases[j].at) {
			return releases[i].at.Before(releases[j].at)
		}
		if releases[i].tag != releases[j].tag {
			return releases[i].tag < releases[j].tag
		}
		return releases[i].target < releases[j].target
	})
	return releases, oldest, true
}

type processExitCoder interface{ ExitCode() int }

// githubReleaseContains treats only exit 1 as a negative ancestry answer.
// Missing objects and every other failure stay unknown.
func githubReleaseContains(ctx context.Context, env board.Env, merge, target string) (bool, error) {
	_, err := env.Run.Run(ctx, env.Dir, []string{"git", "merge-base", "--is-ancestor", merge, target})
	if err == nil {
		return true, nil
	}
	var exit processExitCoder
	if errors.As(err, &exit) {
		if exit.ExitCode() == 1 {
			return false, nil
		}
		return false, err
	}
	var coded *exitcode.ExitCodeError
	if errors.As(err, &coded) && coded.Code == 1 {
		return false, nil
	}
	return false, err
}
