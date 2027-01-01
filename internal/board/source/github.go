package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/lock"
)

// GitHubQuerySchema versions the query and its cache entries: a cache entry
// written for another schema is a miss.
const GitHubQuerySchema = "amq/board-github/v9"

// maxGitHubRepos bounds the aliases in the one query.
const maxGitHubRepos = 10

// maxBodyBytes is how much of a PR body is kept for bead id mentions;
// GraphQL cannot truncate on the server.
const maxBodyBytes = 4096

// GitHub reads open pull requests and issues of the project's GitHub
// repositories with one `gh api graphql` call, plus one per further page of
// review requests up to maxAttentionPages, cached on disk for the TTL,
// because each gh call that reads the token can prompt the keychain.
type GitHub struct {
	Repos                    []string          // configured owner/repo, added to the origin remote
	ReposRefused             bool              // the setting was refused or not readable: empty Repos is not "none set"
	Humans                   []string          // GitHub logins of the owner
	Identities               map[string]string // login -> AMQ handle
	ReadyToMergeWaitsOnHuman bool
	// ShippedWindow, when positive, is how far back merged PRs and closed
	// issues must be complete; a shorter listing says from when it is.
	ShippedWindow time.Duration
	Timeout       time.Duration // positive bounds the complete read
	TTL           time.Duration
	Refresh       bool  // ignore a fresh cache entry
	Cache         Cache // nil: no cache
	// Account is the viewer login of a token the caller holds and passes
	// to gh (serve's token_once). It replaces the configured login as the
	// cache identity, since an account switch changes that login but not
	// the token. Empty: the configured login.
	Account string
	// FollowPrivate explicitly opts ReadFollowed into private and internal
	// repositories outside the board. Off by default.
	FollowPrivate bool
}

func (GitHub) Name() string { return "github" }

func (g GitHub) Discover(env board.Env) (bool, board.Result) {
	if _, err := env.LookPath("gh"); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), board.SourceTimeout)
		defer cancel()
		_, _, absent, _ := g.repositorySet(ctx, env)
		return false, board.Result{Detail: "gh not on PATH", HomeAbsent: absent}
	}
	return true, board.Result{}
}

var githubFeeds = []board.Column{board.ColumnWaiting, board.ColumnInFlight, board.ColumnUnclaimed}

// gitNoSuchRemote is the exit code of `git remote get-url` for a remote the
// repository does not have.
const gitNoSuchRemote = 2

// GitHubRepoSet is the repo set a read uses: the origin remote when it is on
// github.com, plus the configured repos, normalized and sorted.
func (g GitHub) RepoSet(ctx context.Context, env board.Env) []string {
	repos, _, _, _ := g.repositorySet(ctx, env)
	return repos
}

// repositorySet also says whether the project names no GitHub repository at
// all. A git command that failed, a refused setting, and an origin on a GitHub
// host that the board refuses, such as one that holds credentials, are not that.
// unread is the error of a git command that did not say whether there is an
// origin: the set then lacks a repository it may have.
func (g GitHub) repositorySet(ctx context.Context, env board.Env) (_ []string, _ map[string]string, absent bool, unread error) {
	repos := append([]string(nil), g.Repos...)
	roots := map[string]string{}
	noneSet := len(g.Repos) == 0 && !g.ReposRefused
	out, err := env.Run.Run(ctx, env.Dir, []string{"git", "remote", "get-url", "origin"})
	if err != nil {
		if exitcode.GetExitCode(err) != gitNoSuchRemote && !OutsideGit(err) {
			unread = err
		}
		absent = noneSet && ctx.Err() == nil && unread == nil
	} else {
		absent = noneSet && !strings.Contains(strings.ToLower(string(out)), "github")
		if repo, ok := GitHubRemoteRepo(strings.TrimSpace(string(out))); ok {
			repo = strings.ToLower(repo)
			repos = append(repos, repo)
			roots[filepath.Clean(env.Dir)] = repo
			if worktrees, err := projectWorktrees(ctx, env); err == nil {
				for root := range worktrees {
					roots[root] = repo
				}
			}
		}
	}
	return board.NormalizeRepos(repos), roots, absent, unread
}

func (g GitHub) Read(ctx context.Context, env board.Env) (res board.Result) {
	if g.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.Timeout)
		defer cancel()
	}
	repos, repositoryRoots, absent, _ := g.repositorySet(ctx, env)
	localRepo := repositoryRoots[filepath.Clean(env.Dir)]
	defer func() { res.RepositoryRoots = repositoryRoots }()
	if len(repos) == 0 {
		return board.Result{Status: board.StatusUnavailable, HomeAbsent: absent, Detail: "no github.com origin remote and no forges.github.repos"}
	}
	if len(repos) > maxGitHubRepos {
		return board.Result{Status: board.StatusDegraded, ReadFailed: true, Detail: fmt.Sprintf("%d repos configured; at most %d", len(repos), maxGitHubRepos), ObservedAt: env.Now(), Feeds: githubFeeds}
	}
	key := CacheKey{Host: "github.com", Repos: repos, Schema: GitHubQuerySchema}
	if g.Cache == nil {
		res, _ := g.fetch(ctx, env, repos, localRepo, nil)
		return res
	}
	// The configured login, known before any gh call that reads the token,
	// names the refresh lock and this read's records. The response itself is
	// stored only under the viewer login it names, and a viewer record maps
	// the configured login to that viewer, so a renamed account still finds
	// its entry and one viewer's data never sits under another login.
	login := key
	if login.Account = g.Account; login.Account == "" {
		login.Account = githubAccount(ctx, env)
	}
	if login.Account == "" {
		return g.refresh(ctx, env, repos, localRepo, key, false)
	}
	if res, ok := g.cached(login, repos, env.Now()); ok {
		return res
	}
	// Each gh call can prompt the keychain, so board runs refresh one at a
	// time: a run that waited reads the entry the other run wrote, or the
	// failure it recorded, instead of calling gh again.
	err := g.Cache.Locked(login, func() bool { return ctx.Err() != nil }, func() error {
		var ok bool
		if res, ok = g.cached(login, repos, env.Now()); ok {
			return nil
		}
		if res, ok = g.failedRecently(login, repos, env.Now()); ok {
			return nil
		}
		res = g.refresh(ctx, env, repos, localRepo, login, true)
		return nil
	})
	switch {
	case err == nil:
		return res
	case errors.Is(err, lock.ErrStopped):
		return g.lastAs(login, repos, env.Now(), "another board run is refreshing GitHub")
	default:
		// No lock to take (a platform without advisory locks, an unusable
		// cache directory): refresh unlocked, as a read without a cache does.
		return g.refresh(ctx, env, repos, localRepo, login, true)
	}
}

// refreshFailureHold is how long a failed refresh stands for the next runs,
// which show the last entry with the failure instead of calling gh again.
const refreshFailureHold = 60 * time.Second

const (
	githubViewerSchema = GitHubQuerySchema + "/viewer"
	githubFailedSchema = GitHubQuerySchema + "/refresh-failed"
)

type githubViewerRecord struct {
	Viewer string `json:"viewer"`
}

type githubFailedRecord struct {
	Detail string `json:"detail"`
}

func (g GitHub) putRecord(login CacheKey, schema string, at time.Time, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	login.Schema = schema
	return g.Cache.Put(login, at, data)
}

func (g GitHub) record(login CacheKey, schema string, v any) (time.Time, bool) {
	login.Schema = schema
	data, at, ok := g.Cache.Last(login)
	if !ok || json.Unmarshal(data, v) != nil {
		return time.Time{}, false
	}
	return at, true
}

// entryKey is the key of the entry the last successful refresh under login
// stored: the same repos and query, under the viewer login.
func (g GitHub) entryKey(login CacheKey) (CacheKey, bool) {
	var v githubViewerRecord
	if _, ok := g.record(login, githubViewerSchema, &v); !ok || v.Viewer == "" {
		return CacheKey{}, false
	}
	login.Account = v.Viewer
	return login, true
}

// cached is the read a fresh entry for login serves, unless Refresh is set.
// A recent failed refresh newer than the entry degrades it.
func (g GitHub) cached(login CacheKey, repos []string, now time.Time) (board.Result, bool) {
	if g.Refresh {
		return board.Result{}, false
	}
	key, ok := g.entryKey(login)
	if !ok {
		return board.Result{}, false
	}
	resp, fetchedAt, ok := g.Cache.Get(key, now, g.TTL)
	if !ok {
		return board.Result{}, false
	}
	if res, failed := g.failedRecently(login, repos, now); failed {
		return res, true
	}
	return g.Build(resp, repos, fetchedAt, nil), true
}

// failedRecently is the read while a refresh under login that failed after
// the last stored entry is younger than refreshFailureHold. Refresh skips it.
func (g GitHub) failedRecently(login CacheKey, repos []string, now time.Time) (board.Result, bool) {
	if g.Refresh {
		return board.Result{}, false
	}
	var f githubFailedRecord
	failedAt, ok := g.record(login, githubFailedSchema, &f)
	if age := now.Sub(failedAt); !ok || age < 0 || age >= refreshFailureHold {
		return board.Result{}, false
	}
	if key, ok := g.entryKey(login); ok {
		if _, fetchedAt, ok := g.Cache.Last(key); ok && !fetchedAt.Before(failedAt) {
			return board.Result{}, false
		}
	}
	detail := board.PublicSourceDetail("github", f.Detail)
	return g.lastAs(login, repos, now, "GitHub refresh failed at "+failedAt.UTC().Format(time.RFC3339)+": "+detail), true
}

// lastAs is the last entry for login at any age, degraded with detail, or a
// degraded result without items when there is none. It never calls gh.
func (g GitHub) lastAs(login CacheKey, repos []string, now time.Time, detail string) board.Result {
	if key, ok := g.entryKey(login); ok {
		if resp, fetchedAt, ok := g.Cache.Last(key); ok {
			res := g.Build(resp, repos, fetchedAt, nil)
			if res.Status == board.StatusOK {
				res.ReadFailed = true
				res.Status, res.Detail = board.StatusDegraded, detail+"; showing data from "+fetchedAt.UTC().Format(time.RFC3339)
				return res
			}
		}
	}
	return board.Result{Status: board.StatusDegraded, ReadFailed: true, Detail: detail + "; no cached data", ObservedAt: now, Feeds: githubFeeds, Version: GitHubQuerySchema}
}

// refresh calls gh and stores an OK response under the viewer login it
// names. With record set, login is the configured login: a success records
// login's viewer, and a failure is recorded for refreshFailureHold and shows
// the last entry when the failed read has no items of its own.
func (g GitHub) refresh(ctx context.Context, env board.Env, repos []string, localRepo string, login CacheKey, record bool) board.Result {
	now := env.Now()
	var previous []byte
	if g.Cache != nil {
		if key, ok := g.entryKey(login); ok {
			previous, _, _ = g.Cache.Last(key)
		}
	}
	res, out := g.fetch(ctx, env, repos, localRepo, previous)
	if res.Status != board.StatusOK {
		if !record {
			return res
		}
		// Stamped when the call returned, so a slow failing call does not
		// use up the hold.
		failedAt := env.Now()
		recErr := g.putRecord(login, githubFailedSchema, failedAt, githubFailedRecord{Detail: res.Detail})
		if len(res.Items) == 0 {
			if last := g.lastAs(login, repos, failedAt, "GitHub refresh failed: "+res.Detail); len(last.Items) > 0 {
				res = last
			}
		}
		if recErr != nil {
			log.Printf("amq-board: GitHub failure record: %q", recErr.Error())
			res.Detail += "; " + board.PublicCommandDetail("failure not recorded", recErr)
		}
		return res
	}
	viewer := githubViewer(out)
	if viewer == "" {
		res.Detail = "cache not written: response names no viewer"
		return res
	}
	key := login
	key.Account = viewer
	err := g.Cache.Put(key, now, out)
	if err == nil && record {
		err = g.putRecord(login, githubViewerSchema, now, githubViewerRecord{Viewer: viewer})
	}
	if err != nil {
		log.Printf("amq-board: GitHub cache write: %q", err.Error())
		res.Detail = board.PublicCommandDetail("cache not written", err)
	}
	return res
}

// fetch runs the query and its review-request pages.
func (g GitHub) fetch(ctx context.Context, env board.Env, repos []string, localRepo string, previous []byte) (board.Result, []byte) {
	now := env.Now()
	out, err := env.Run.Run(ctx, env.Dir, GitHubQueryArgv(repos))
	if err != nil {
		return g.Build(nil, repos, now, err), nil
	}
	out, pageErr := githubAttentionPages(ctx, env, repos, out)
	out = githubAttachReleaseEvidence(ctx, env, repos, localRepo, previous, out)
	res := g.Build(out, repos, now, nil)
	if pageErr != nil && res.Status == board.StatusOK {
		res.Status, res.Detail = board.StatusDegraded, board.PublicCommandDetail("review request search failed", pageErr)
	}
	return res, out
}

// githubAccount is the account a gh call runs as, or "" when it is not
// known. GH_TOKEN and GITHUB_TOKEN take precedence over the stored login, so
// with either set the configured user says nothing about whose data a cached
// entry holds.
func githubAccount(ctx context.Context, env board.Env) string {
	for _, name := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		if os.Getenv(name) != "" {
			return ""
		}
	}
	out, err := env.Run.Run(ctx, env.Dir, []string{"gh", "config", "get", "user", "-h", "github.com"})
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(out)))
}

// GitHubRemoteRepo extracts owner/repo from a github.com remote URL.
func GitHubRemoteRepo(url string) (string, bool) {
	return boardcontract.GitHubRemoteRepo(url)
}

// githubHeadChecks selects the head commit's check rollup. Open and merged
// PRs both need it: the retro joins a landed PR's CI by its reviewed head, so
// merged PRs must carry their head commit's checks, not just the merge commit.
const githubHeadChecks = `commits(last: 1) { nodes { commit { oid statusCheckRollup {
          state
          contexts(first: 50) { pageInfo { hasNextPage } nodes { ... on CheckRun { name detailsUrl conclusion startedAt databaseId checkSuite { app { slug } workflowRun { workflow { id } } } }
            ... on StatusContext { context targetUrl state createdAt } } }
        } } } }`

const githubPRFields = `number title body url headRefName baseRefName isDraft mergeable mergeStateStatus reviewDecision createdAt updatedAt
        author { login }
        reviewRequests(first: 10) { totalCount pageInfo { hasNextPage }
          nodes { requestedReviewer { ... on User { login } ... on Team { slug } } } }
        reviews(last: 20) { totalCount pageInfo { hasPreviousPage } nodes { state databaseId body author { login } commit { oid } } }
        ` + githubHeadChecks

// GitHubQueryArgv builds the one query: one alias per repo plus the search
// for PRs that request the viewer's review. Owner and repo names reach the
// query only as variables.
func GitHubQueryArgv(repos []string) []string {
	var vars, aliases strings.Builder
	argv := []string{"gh", "api", "graphql", "--hostname", "github.com"}
	for i, r := range repos {
		owner, name, _ := strings.Cut(r, "/")
		fmt.Fprintf(&vars, ", $owner%d: String!, $name%d: String!", i, i)
		fmt.Fprintf(&aliases, `
  r%d: repository(owner: $owner%d, name: $name%d) {
    pullRequests(states: OPEN, first: 50, orderBy: {field: UPDATED_AT, direction: DESC}) {
      totalCount
      pageInfo { hasNextPage }
      nodes { %s }
    }
    issues(states: OPEN, first: 50, orderBy: {field: UPDATED_AT, direction: DESC}) {
      totalCount
      pageInfo { hasNextPage }
      nodes { number title body url createdAt updatedAt assignees(first: 5) { nodes { login } } }
    }
    merged: pullRequests(states: MERGED, first: 100, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage }
      nodes { number title body url headRefName baseRefName isCrossRepository createdAt updatedAt mergedAt mergeCommit { oid } author { login } %s }
    }
    closed: issues(states: CLOSED, first: 100, orderBy: {field: UPDATED_AT, direction: DESC}) {
      pageInfo { hasNextPage }
      nodes { number title body url updatedAt closedAt stateReason }
    }
    latestRelease { tagName publishedAt }
    releases(first: 100, orderBy: {field: CREATED_AT, direction: DESC}) {
      pageInfo { hasNextPage }
      nodes { tagName publishedAt isDraft isPrerelease tagCommit { oid } }
    }
    defaultBranchRef { name }
  }`, i, i, i, githubPRFields, githubHeadChecks)
		argv = append(argv, "-f", fmt.Sprintf("owner%d=%s", i, owner), "-f", fmt.Sprintf("name%d=%s", i, name))
	}
	query := fmt.Sprintf(`query Board($attention: String!%s) {
  viewer { login }%s
  attention: search(type: ISSUE, first: 50, query: $attention) {%s
  }
}`, vars.String(), aliases.String(), githubAttentionFields)
	return append(argv, "-f", "attention="+githubAttentionQuery(repos), "-f", "query="+query)
}

const githubAttentionFields = `
    issueCount
    pageInfo { hasNextPage endCursor }
    nodes { ... on PullRequest { number title url createdAt updatedAt author { login } repository { nameWithOwner } } }`

// maxAttentionPages bounds the review-request search per read, the first
// page included; what is left over is counted as not fetched.
const maxAttentionPages = 5

func githubAttentionQuery(repos []string) string {
	q := "is:pr is:open review-requested:@me"
	for _, r := range repos {
		q += " repo:" + r
	}
	return q
}

func githubAttentionPageArgv(repos []string, after string) []string {
	query := `query BoardAttention($attention: String!, $after: String!) {
  attention: search(type: ISSUE, first: 50, after: $after, query: $attention) {` + githubAttentionFields + `
  }
}`
	return []string{"gh", "api", "graphql", "--hostname", "github.com",
		"-f", "attention=" + githubAttentionQuery(repos), "-f", "after=" + after, "-f", "query=" + query}
}

type ghAttention struct {
	IssueCount int `json:"issueCount"`
	PageInfo   struct {
		HasNextPage bool   `json:"hasNextPage"`
		EndCursor   string `json:"endCursor"`
	} `json:"pageInfo"`
	Nodes []json.RawMessage `json:"nodes"`
}

// githubAttentionPages follows the review-request search of the first
// response for up to maxAttentionPages pages and returns that response with
// the nodes of every fetched page and the last page's pageInfo, so the
// result and its cache entry stay one document. A response it cannot read is
// returned unchanged for Build to judge. A failed page stops the paging; the
// pages fetched so far are kept and the error is returned.
func githubAttentionPages(ctx context.Context, env board.Env, repos []string, resp []byte) ([]byte, error) {
	var top, data map[string]json.RawMessage
	if json.Unmarshal(resp, &top) != nil || top["errors"] != nil || json.Unmarshal(top["data"], &data) != nil || data == nil {
		return resp, nil
	}
	var att ghAttention
	if raw, ok := data["attention"]; !ok || json.Unmarshal(raw, &att) != nil {
		return resp, nil
	}
	if !att.PageInfo.HasNextPage {
		return resp, nil
	}
	var pageErr error
	for page := 1; page < maxAttentionPages && att.PageInfo.HasNextPage && att.PageInfo.EndCursor != ""; page++ {
		out, err := env.Run.Run(ctx, env.Dir, githubAttentionPageArgv(repos, att.PageInfo.EndCursor))
		if err != nil {
			pageErr = err
			break
		}
		var next struct {
			Data struct {
				Attention *ghAttention `json:"attention"`
			} `json:"data"`
			Errors []struct {
				Message string `json:"message"`
			} `json:"errors"`
		}
		if err := json.Unmarshal(out, &next); err != nil {
			pageErr = fmt.Errorf("page %d unreadable: %w", page+1, err)
			break
		}
		if len(next.Errors) > 0 || next.Data.Attention == nil {
			msg := "no answer"
			if len(next.Errors) > 0 {
				msg = next.Errors[0].Message
			}
			pageErr = fmt.Errorf("page %d: %s", page+1, msg)
			break
		}
		att.Nodes = append(att.Nodes, next.Data.Attention.Nodes...)
		att.PageInfo = next.Data.Attention.PageInfo
		att.IssueCount = next.Data.Attention.IssueCount
	}
	var err error
	if data["attention"], err = json.Marshal(att); err != nil {
		return resp, err
	}
	if top["data"], err = json.Marshal(data); err != nil {
		return resp, err
	}
	merged, err := json.Marshal(top)
	if err != nil {
		return resp, err
	}
	return merged, pageErr
}

type ghLogin struct {
	Login string `json:"login"`
}

type ghPR struct {
	Number            int     `json:"number"`
	Title             string  `json:"title"`
	Body              string  `json:"body"`
	URL               string  `json:"url"`
	HeadRefName       string  `json:"headRefName"`
	IsDraft           bool    `json:"isDraft"`
	Mergeable         string  `json:"mergeable"`
	ReviewDecision    *string `json:"reviewDecision"`
	IsCrossRepository bool    `json:"isCrossRepository"`
	MergeStateStatus  string  `json:"mergeStateStatus"`
	MergeCommit       struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
	Release        *ghReleaseEvidence `json:"amqRelease,omitempty"`
	CreatedAt      string             `json:"createdAt"`
	UpdatedAt      string             `json:"updatedAt"`
	MergedAt       string             `json:"mergedAt"`
	BaseRefName    string             `json:"baseRefName"`
	Author         *ghLogin           `json:"author"`
	ReviewRequests struct {
		TotalCount int `json:"totalCount"`
		Nodes      []struct {
			RequestedReviewer struct {
				Login string `json:"login"`
				Slug  string `json:"slug"`
			} `json:"requestedReviewer"`
		} `json:"nodes"`
	} `json:"reviewRequests"`
	Reviews struct {
		TotalCount int                             `json:"totalCount"`
		PageInfo   *struct{ HasPreviousPage bool } `json:"pageInfo"`
		Nodes      []struct {
			State      string
			Body       string
			Author     *ghLogin
			DatabaseID int64
			Commit     struct{ OID string }
		} `json:"nodes"`
	} `json:"reviews"`
	Commits struct {
		Nodes []struct {
			Commit struct {
				OID               string `json:"oid"`
				StatusCheckRollup *struct {
					State    string `json:"state"`
					Contexts struct {
						ghPage
						Nodes []ghStatusContext `json:"nodes"`
					} `json:"contexts"`
				} `json:"statusCheckRollup"`
			} `json:"commit"`
		} `json:"nodes"`
	} `json:"commits"`
}

type ghIssue struct {
	Number    int    `json:"number"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	URL       string `json:"url"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
	ClosedAt  string `json:"closedAt"`
	// StateReason is COMPLETED or NOT_PLANNED on a closed issue.
	StateReason string `json:"stateReason"`
	Assignees   struct {
		Nodes []ghLogin `json:"nodes"`
	} `json:"assignees"`
}

type ghPage struct {
	TotalCount int `json:"totalCount"`
	PageInfo   struct {
		HasNextPage bool `json:"hasNextPage"`
	} `json:"pageInfo"`
}

type ghRepo struct {
	PullRequests struct {
		ghPage
		Nodes []ghPR `json:"nodes"`
	} `json:"pullRequests"`
	Issues struct {
		ghPage
		Nodes []ghIssue `json:"nodes"`
	} `json:"issues"`
	Merged struct {
		ghPage
		Nodes []ghPR `json:"nodes"`
	} `json:"merged"`
	Closed struct {
		ghPage
		Nodes []ghIssue `json:"nodes"`
	} `json:"closed"`
	LatestRelease *struct {
		TagName     string `json:"tagName"`
		PublishedAt string `json:"publishedAt"`
	} `json:"latestRelease"`
	Releases         *ghReleaseConnection `json:"releases"`
	DefaultBranchRef *struct {
		Name string `json:"name"`
	} `json:"defaultBranchRef"`
}

type ghResponse struct {
	Data struct {
		Viewer    ghLogin `json:"viewer"`
		Attention struct {
			IssueCount int `json:"issueCount"`
			PageInfo   struct {
				HasNextPage bool `json:"hasNextPage"`
			} `json:"pageInfo"`
			Nodes []struct {
				Number     int      `json:"number"`
				Title      string   `json:"title"`
				URL        string   `json:"url"`
				CreatedAt  string   `json:"createdAt"`
				UpdatedAt  string   `json:"updatedAt"`
				Author     *ghLogin `json:"author"`
				Repository struct {
					NameWithOwner string `json:"nameWithOwner"`
				} `json:"repository"`
			} `json:"nodes"`
		} `json:"attention"`
	} `json:"data"`
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

func githubViewer(resp []byte) string {
	var r ghResponse
	if json.Unmarshal(resp, &r) != nil {
		return ""
	}
	return strings.ToLower(r.Data.Viewer.Login)
}

// Build maps one GraphQL response for the repo set (alias r<i> is repos[i])
// into a result. It is pure.
func (g GitHub) Build(resp []byte, repos []string, fetchedAt time.Time, runErr error) board.Result {
	res := board.Result{Status: board.StatusOK, ObservedAt: fetchedAt, Feeds: githubFeeds, Version: GitHubQuerySchema}
	if runErr != nil {
		res.ReadFailed = true
		res.Status, res.Detail = board.StatusDegraded, board.PublicCommandDetail("gh api graphql failed", runErr)
		return res
	}
	var r ghResponse
	if err := json.Unmarshal(resp, &r); err != nil {
		res.ReadFailed = true
		res.Status, res.Detail = board.StatusDegraded, "GraphQL response unreadable"
		return res
	}
	if len(r.Errors) > 0 {
		res.ReadFailed = true
		res.Status, res.Detail = board.StatusDegraded, "GitHub GraphQL query failed"
		return res
	}
	results, err := githubRepos(resp, repos)
	if err != nil {
		res.ReadFailed = true
		res.Status, res.Detail = board.StatusDegraded, "GraphQL response unreadable"
		return res
	}
	m := githubMapper{g: g, viewer: strings.ToLower(r.Data.Viewer.Login), attention: map[board.Ref]bool{}}
	for _, n := range r.Data.Attention.Nodes {
		if owner, name, ok := strings.Cut(n.Repository.NameWithOwner, "/"); ok {
			if ref, ok := board.ForgeItem("github.com", owner, name, n.Number); ok {
				m.attention[ref] = true
			}
		}
	}

	var gaps []string
	seen := map[board.Ref]bool{}
	morePRs, moreIssues := 0, 0
	var shippedFloor time.Time
	for _, rr := range results {
		m.defaultBranch = ""
		if rr.repo.DefaultBranchRef != nil {
			m.defaultBranch = rr.repo.DefaultBranchRef.Name
		}
		for _, pr := range rr.repo.PullRequests.Nodes {
			res.CommitChecks = append(res.CommitChecks, githubCommitChecks(rr.slug, pr))
			if it, ok := m.pr(rr.slug, pr); ok {
				seen[it.Ref] = true
				res.Items = append(res.Items, it)
			} else {
				res.Coverage.Skipped++
			}
		}
		for _, is := range rr.repo.Issues.Nodes {
			if it, ok := m.issue(rr.slug, is); ok {
				res.Items = append(res.Items, it)
			} else {
				res.Coverage.Skipped++
			}
		}
		// The merged and closed lists run newest update first. A merge or
		// close never comes after the item's last update, so a cut list is
		// complete back to its oldest fetched update and no further.
		// Each cut list has its own floor; together they are complete only
		// back to the later one.
		if rr.repo.Merged.PageInfo.HasNextPage {
			var updated []string
			for _, pr := range rr.repo.Merged.Nodes {
				updated = append(updated, pr.UpdatedAt)
			}
			if t := oldestTime(updated); t.After(shippedFloor) {
				shippedFloor = t
			}
		}
		if rr.repo.Closed.PageInfo.HasNextPage {
			var updated []string
			for _, is := range rr.repo.Closed.Nodes {
				updated = append(updated, is.UpdatedAt)
			}
			if t := oldestTime(updated); t.After(shippedFloor) {
				shippedFloor = t
			}
		}
		for _, pr := range rr.repo.Merged.Nodes {
			res.CommitChecks = append(res.CommitChecks, githubCommitChecks(rr.slug, pr))
			if it, ok := m.pr(rr.slug, pr); ok {
				if rr.repo.DefaultBranchRef != nil {
					it.Evidence = append(it.Evidence, board.Evidence{Field: "default_base_merge", Value: strconv.FormatBool(pr.BaseRefName == rr.repo.DefaultBranchRef.Name), At: it.UpdatedAt})
				}
				if release := rr.repo.LatestRelease; release != nil && release.PublishedAt != "" && rr.repo.DefaultBranchRef != nil && pr.BaseRefName == rr.repo.DefaultBranchRef.Name {
					it.Evidence = append(it.Evidence, board.Evidence{Field: "latest_release", Value: release.TagName + "@" + release.PublishedAt, At: it.UpdatedAt})
				}
				res.Items = append(res.Items, it)
			} else {
				res.Coverage.Skipped++
			}
		}
		for _, is := range rr.repo.Closed.Nodes {
			// An issue closed as not planned is not shipped work.
			if is.StateReason != "COMPLETED" {
				continue
			}
			if it, ok := m.issue(rr.slug, is); ok {
				res.Items = append(res.Items, it)
			} else {
				res.Coverage.Skipped++
			}
		}
		if rr.repo.PullRequests.PageInfo.HasNextPage {
			morePRs += rr.repo.PullRequests.TotalCount - len(rr.repo.PullRequests.Nodes)
		}
		if rr.repo.Issues.PageInfo.HasNextPage {
			moreIssues += rr.repo.Issues.TotalCount - len(rr.repo.Issues.Nodes)
		}
	}
	// A review requested on a PR past the first page still reaches the
	// owner's queue from the search.
	for _, n := range r.Data.Attention.Nodes {
		owner, name, _ := strings.Cut(n.Repository.NameWithOwner, "/")
		ref, ok := board.ForgeItem("github.com", owner, name, n.Number)
		if !ok || seen[ref] {
			continue
		}
		pr := ghPR{Number: n.Number, Title: n.Title, URL: n.URL, CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt, Author: n.Author}
		if it, ok := m.pr(owner+"/"+name, pr); ok {
			res.Items = append(res.Items, it)
		}
	}
	moreAttention := 0
	if r.Data.Attention.PageInfo.HasNextPage {
		moreAttention = r.Data.Attention.IssueCount - len(r.Data.Attention.Nodes)
	}
	res.Coverage.Truncated = morePRs + moreIssues + moreAttention
	if g.ShippedWindow > 0 && shippedFloor.After(fetchedAt.Add(-g.ShippedWindow)) {
		res.Coverage.Window = "merged PRs and closed issues since " + shippedFloor.UTC().Format(time.RFC3339)
		gaps = append(gaps, "merged PRs and closed issues before "+shippedFloor.UTC().Format(time.RFC3339))
	}
	if morePRs > 0 {
		gaps = append(gaps, fmt.Sprintf("%d more PRs not fetched", morePRs))
	}
	if moreIssues > 0 {
		gaps = append(gaps, fmt.Sprintf("%d more issues not fetched", moreIssues))
	}
	if moreAttention > 0 {
		gaps = append(gaps, fmt.Sprintf("%d more review requests not fetched", moreAttention))
	}
	if res.Coverage.Skipped > 0 {
		gaps = append(gaps, fmt.Sprintf("%d records failed validation", res.Coverage.Skipped))
	}
	res.Coverage.Detail = strings.Join(gaps, "; ")
	return res
}

type repoResult struct {
	slug string
	repo ghRepo
}

// githubRepos reads alias r<i> as repos[i]. A null alias (a repo that does
// not exist or is not visible) yields nothing. A response without data, or
// without an alias the query asked for, did not answer the query: it is an
// error, never an empty repo set.
func githubRepos(resp []byte, repos []string) ([]repoResult, error) {
	var raw struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(resp, &raw); err != nil {
		return nil, err
	}
	if raw.Data == nil {
		return nil, errors.New("no data")
	}
	var out []repoResult
	for i, slug := range repos {
		msg, ok := raw.Data["r"+strconv.Itoa(i)]
		if !ok {
			return nil, fmt.Errorf("no answer for %s", slug)
		}
		if string(msg) == "null" {
			continue
		}
		var repo ghRepo
		if err := json.Unmarshal(msg, &repo); err != nil {
			return nil, err
		}
		out = append(out, repoResult{slug: slug, repo: repo})
	}
	return out, nil
}

var githubItemURLRe = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/(?:pull|issues)/[0-9]+$`)

type githubMapper struct {
	g             GitHub
	defaultBranch string
	viewer        string
	attention     map[board.Ref]bool
}

// ownerWords is the one name for a person on a face: the viewer reads
// "your account", never "you"; an outside login reads "contributor"; an
// unknown login reads "contributor" too. A mapped agent or a listed human
// keeps
// its own owner.
func (m githubMapper) ownerWords(login string) string {
	o := m.owner(login)
	switch o.Kind {
	case board.OwnerHuman:
		if login != "" && strings.EqualFold(login, m.viewer) {
			return "your account"
		}
		return o.Display
	case board.OwnerContributor:
		return "contributor"
	}
	return o.Display
}

// owner maps a login. An outside login is a contributor, not an unmapped
// owner: a person the forge names is a person on every face, and only a
// tracker assignee the roster cannot resolve reads "not mapped:".
func (m githubMapper) owner(login string) board.Owner {
	l := strings.ToLower(login)
	switch l {
	case "":
		return board.Owner{Kind: board.OwnerContributor, Display: "ghost"}
	case m.viewer:
		return board.Owner{Kind: board.OwnerHuman, Display: login}
	}
	for _, h := range m.g.Humans {
		if strings.EqualFold(h, login) {
			return board.Owner{Kind: board.OwnerHuman, Display: login}
		}
	}
	if handle, ok := m.g.Identities[l]; ok {
		return board.Owner{Kind: board.OwnerAgent, Handle: handle, Display: login}
	}
	return board.Owner{Kind: board.OwnerContributor, Display: login}
}

func httpsGitHubURL(u string) string {
	if githubItemURLRe.MatchString(u) {
		return u
	}
	return ""
}

var sharedLoginReviewerRe = regexp.MustCompile(`(?i)(?:exact-head review|re-check) by \x60([a-z0-9][a-z0-9_-]*)\x60`)

// sharedLoginReviewer reads only an explicit seat-attribution convention.
// A shared GitHub login alone cannot prove which seat wrote a review, and a
// same-login review never changes GitHub's independent approval decision.
func sharedLoginReviewer(body string) string {
	match := sharedLoginReviewerRe.FindStringSubmatch(body)
	if len(match) != 2 {
		return ""
	}
	return strings.ToLower(match[1])
}

type ghFailedCheck struct{ name, url string }

type ghStatusContext = boardcontract.GitHubStatusContext

func githubCommitChecks(slug string, pr ghPR) board.CommitChecks {
	result := board.CommitChecks{Repository: slug, Runs: []board.CheckRun{}}
	if len(pr.Commits.Nodes) == 0 {
		return result
	}
	commit := pr.Commits.Nodes[len(pr.Commits.Nodes)-1].Commit
	result.SHA = commit.OID
	if commit.StatusCheckRollup == nil {
		return result
	}
	rollup := commit.StatusCheckRollup
	result.Verdict, _ = projectHeadChecks(rollup.State, rollup.Contexts.Nodes, rollup.Contexts.PageInfo.HasNextPage)
	result.Truncated = rollup.Contexts.PageInfo.HasNextPage
	for _, check := range rollup.Contexts.Nodes {
		run := board.CheckRun{
			ID: check.DatabaseID, Name: check.Name, Context: check.Context,
			StartedAt: check.StartedAt, CreatedAt: check.CreatedAt,
			Workflow: check.CheckSuite.WorkflowRun.Workflow.ID, App: check.CheckSuite.App.Slug,
		}
		if check.Context != "" {
			run.Conclusion = check.State
		} else {
			run.Conclusion = check.Conclusion
		}
		result.Runs = append(result.Runs, run)
	}
	return result
}

func projectHeadChecks(state string, nodes []ghStatusContext, truncated bool) (string, ghFailedCheck) {
	// GitHub's aggregate may count a cancelled or superseded run as a failure.
	// Only a complete set of contexts can establish a replacement aggregate.
	reassess, pending := false, false
	for _, c := range nodes {
		if slices.ContainsFunc(nodes, func(other ghStatusContext) bool { return other.Supersedes(c) }) {
			reassess = true
			continue
		}
		result, name, url := c.Conclusion, c.Name, c.DetailsURL
		if c.Context != "" {
			result, name, url = c.State, c.Context, c.TargetURL
		}
		switch result {
		case "FAILURE", "ERROR", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
			if state != "ERROR" {
				state = "FAILURE"
			}
			return state, ghFailedCheck{name: name, url: url}
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		case "CANCELLED":
			reassess, pending = true, true
		default:
			pending = true
		}
	}
	if reassess && !truncated {
		if pending {
			return "PENDING", ghFailedCheck{}
		}
		if state == "FAILURE" || state == "ERROR" {
			return "SUCCESS", ghFailedCheck{}
		}
	}
	return state, ghFailedCheck{}
}

func (m githubMapper) pr(slug string, pr ghPR) (board.Item, bool) {
	owner, name, _ := strings.Cut(slug, "/")
	ref, ok := board.ForgeItem("github.com", owner, name, pr.Number)
	if !ok {
		return board.Item{}, false
	}
	updated, _ := time.Parse(time.RFC3339, pr.UpdatedAt)
	created, _ := time.Parse(time.RFC3339, pr.CreatedAt)
	author := ""
	if pr.Author != nil {
		author = pr.Author.Login
	}
	authorOwner := m.owner(author)
	// The author's words: one function for every face (ruling B). The
	// login stays in the sheet.
	if w := m.ownerWords(author); w != authorOwner.Display {
		authorOwner = board.Owner{Kind: authorOwner.Kind, Display: w}
	}
	url := httpsGitHubURL(pr.URL)
	decision := ""
	if pr.ReviewDecision != nil {
		decision = *pr.ReviewDecision
	}
	checks, headSHA, checksTruncated := "", "", false
	var failedCheck ghFailedCheck
	if n := pr.Commits.Nodes; len(n) > 0 {
		headSHA = n[len(n)-1].Commit.OID
		if rollup := n[len(n)-1].Commit.StatusCheckRollup; rollup != nil {
			checksTruncated = rollup.Contexts.PageInfo.HasNextPage
			checks, failedCheck = projectHeadChecks(rollup.State, rollup.Contexts.Nodes, checksTruncated)
		}
	}
	it := board.Item{
		Ref:        ref,
		Title:      pr.Title,
		Owner:      authorOwner,
		WaitsOn:    []board.Owner{},
		Relations:  []board.Relation{},
		UpdatedAt:  updated,
		Structural: true,
		Evidence: []board.Evidence{
			{Field: "type", Value: board.ForgePullRequest, Text: "PR #" + strconv.Itoa(pr.Number), At: updated, URL: url},
		},
	}
	fact := func(field, value string) {
		if value != "" {
			it.Evidence = append(it.Evidence, board.Evidence{Field: field, Value: value, At: updated})
		}
	}
	if author != "" {
		// The author's words travel as evidence so every face reads them
		// without re-resolving the viewer: "your account" or "contributor",
		// else the mapped display.
		it.Evidence = append(it.Evidence, board.Evidence{Field: "author", Value: authorOwner.Display, Text: author, At: updated})
	}
	fact("reviewDecision", decision)
	fact("headRefOid", headSHA)
	fact("headRefName", pr.HeadRefName)
	fact("fork_head", strconv.FormatBool(pr.IsCrossRepository))
	fact("baseRefName", pr.BaseRefName)
	fact("defaultBranch", m.defaultBranch)
	fact("mergeStateStatus", pr.MergeStateStatus)
	fact("merge_sha", pr.MergeCommit.OID)
	if pr.Release != nil {
		fact("released_at", pr.Release.ReleasedAt)
		fact("release_reason", pr.Release.Reason)
	}
	fact("reviewRequests", strconv.Itoa(pr.ReviewRequests.TotalCount))
	submittedReviews := 0
	var attributedReviews []string
	reviewState := "unknown"
	reviewsComplete := author != "" && pr.Reviews.PageInfo != nil && !pr.Reviews.PageInfo.HasPreviousPage && pr.Reviews.Nodes != nil && len(pr.Reviews.Nodes) == pr.Reviews.TotalCount
	if reviewsComplete {
		reviewState = "unreviewed"
	}
	// Nodes arrive oldest first. Positive evidence for this head survives a cut window.
	var previous, previousURL string
	for _, review := range pr.Reviews.Nodes {
		if review.State == "PENDING" {
			continue
		}
		if author != "" && review.Author != nil && strings.EqualFold(review.Author.Login, author) {
			// A same-login review is never independent GitHub review
			// evidence: the ordinary facts must not count it or mark the
			// head reviewed, however it is attributed. Only the explicit
			// seat-attribution convention at the exact head surfaces, as
			// separate evidence the board checks against the builder seat.
			if seat := sharedLoginReviewer(review.Body); seat != "" && review.Commit.OID == headSHA && headSHA != "" {
				attributedReviews = append(attributedReviews, seat)
			}
			continue
		}
		submittedReviews++
		if author == "" || review.Author == nil || review.Author.Login == "" {
			if reviewState != "reviewed" {
				reviewState = "unknown"
			}
			continue
		}
		switch review.State {
		case "APPROVED", "CHANGES_REQUESTED", "COMMENTED", "DISMISSED":
		default:
			if reviewState != "reviewed" {
				reviewState = "unknown"
			}
			continue
		}
		switch review.Commit.OID {
		case "":
			if reviewState != "reviewed" {
				reviewState = "unknown"
			}
		case headSHA:
			reviewState = "reviewed"
		default:
			previous = review.Commit.OID
			previousURL = ""
			if review.DatabaseID > 0 && url != "" {
				previousURL = fmt.Sprintf("%s#pullrequestreview-%d", url, review.DatabaseID)
			}
		}
	}
	fact("submittedReviews", strconv.Itoa(submittedReviews))
	// reviews(last:20) may hide an older page: a zero visible count is not
	// evidence of zero independent reviews unless coverage is complete.
	fact("reviewsComplete", strconv.FormatBool(reviewsComplete))
	fact("headReview", reviewState)
	for _, seat := range slices.Compact(attributedReviews) {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "sharedLoginReview", Value: headSHA, Text: seat, At: updated})
	}
	if previous != "" {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "previousReviewCommit", Value: previous, URL: previousURL, At: updated})
	}
	fact("mergeable", pr.Mergeable)
	if failedCheck.name != "" {
		url, _ := httpsURL(failedCheck.url)
		it.Evidence = append(it.Evidence, board.Evidence{Field: "ci_failed_name", Value: failedCheck.name, At: updated}, board.Evidence{Field: "ci_failed_url", Value: url, URL: url, At: updated})
	}
	if !created.IsZero() {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "createdAt", Value: pr.CreatedAt, At: created})
	}
	fact("checks", checks)
	if checksTruncated {
		it.Evidence = append(it.Evidence, board.Evidence{Field: "head_checks_truncated", Value: "true", Text: "Check contexts past 50 are not fetched", At: updated})
	}
	if pr.IsDraft {
		fact("isDraft", "true")
	}

	var reviewers []board.Owner
	viewerRequested := m.attention[ref]
	for _, n := range pr.ReviewRequests.Nodes {
		rv := n.RequestedReviewer
		switch {
		case rv.Login != "":
			if strings.EqualFold(rv.Login, m.viewer) {
				viewerRequested = true
			}
			reviewers = append(reviewers, m.owner(rv.Login))
		case rv.Slug != "":
			reviewers = append(reviewers, board.Owner{Kind: board.OwnerUnmapped, Display: "team " + rv.Slug})
		}
	}
	viewerOwner := board.Owner{Kind: board.OwnerHuman, Display: m.viewer}
	approvedAndGreen := decision == "APPROVED" && checks == "SUCCESS"
	switch {
	case pr.MergedAt != "":
		merged, _ := time.Parse(time.RFC3339, pr.MergedAt)
		it.State = board.StateDone
		it.Reason = board.Reason{Field: "mergedAt", Text: "merged", Since: merged}
	case viewerRequested:
		it.State = board.StateNeedsHuman
		it.WaitsOn = []board.Owner{viewerOwner}
		it.Reason = board.Reason{Field: "reviewRequests", Text: "your review requested"}
	case approvedAndGreen && !pr.IsDraft && pr.Mergeable == "MERGEABLE" && authorOwner.Kind == board.OwnerAgent && m.g.ReadyToMergeWaitsOnHuman:
		it.State = board.StateNeedsHuman
		it.WaitsOn = []board.Owner{viewerOwner}
		it.Reason = board.Reason{Field: "reviewDecision", Text: "ready to merge"}
	default:
		it.State = board.StateActive
		var facts []string
		// Requested changes and failed checks are work for whoever builds the
		// pull request. The owner's account can push for an agent, so that
		// login does not say that a person must act: it is never waited on.
		var builder []board.Owner
		if authorOwner.Kind != board.OwnerHuman {
			builder = []board.Owner{authorOwner}
		}
		switch {
		case decision == "CHANGES_REQUESTED":
			it.WaitsOn = append(it.WaitsOn, builder...)
			facts = append(facts, "changes requested")
		case checks == "FAILURE" || checks == "ERROR":
			it.WaitsOn = append(it.WaitsOn, builder...)
			facts = append(facts, "checks failing")
		case len(reviewers) > 0:
			it.WaitsOn = reviewers
			facts = append(facts, "review requested")
		}
		if approvedAndGreen {
			facts = append(facts, "approved", "checks passing")
		}
		if pr.IsDraft {
			facts = append(facts, "draft")
		}
		if pr.Mergeable == "CONFLICTING" {
			facts = append(facts, "conflicting")
		}
		// A plain open PR has been open since createdAt. Every fact above
		// (a review request, requested changes, checks, approval, draft,
		// conflict) can begin later at a time no fetched field records, so
		// its since stays unknown rather than too early.
		text, since := "open PR", created
		if len(facts) > 0 {
			text, since = strings.Join(facts, "; "), time.Time{}
		}
		it.Reason = board.Reason{Field: "reviewDecision", Text: text, Since: since}
	}

	if br, ok := board.Branch("github.com", owner, name, pr.HeadRefName); ok {
		it.Relations = append(it.Relations, board.Relation{Kind: board.RelationRelated, To: br, Basis: "headRefName"})
	}
	body := pr.Body
	if len(body) > maxBodyBytes {
		body = body[:maxBodyBytes]
	}
	if sentence := board.Sentence(body); sentence != "" {
		it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldSummary, Text: sentence, At: updated})
	}
	for _, src := range []struct{ text, basis string }{{pr.Title, "title mention"}, {body, "body mention"}, {pr.HeadRefName, "branch name"}} {
		for _, tok := range board.BeadTokens(src.text) {
			it.Mentions = append(it.Mentions, board.Mention{Token: tok, Basis: src.basis})
		}
	}
	// A body line that is exactly "Bead: <id>" claims the same work. One
	// bead named joins it; two
	// different lines make the claim ambiguous and join nothing, and the
	// side sheet says why. A bare mention above stays a names note.
	first, second := beadTrailer(body)
	switch {
	case first != "" && second == "":
		if ref, ok := board.Bead(first); ok {
			it.Relations = append(it.Relations, board.Relation{Kind: board.RelationSameWork, To: ref, Basis: "pr_trailer"})
		}
	case first != "" && second != "":
		it.Evidence = append(it.Evidence, board.Evidence{Field: "bead_trailer", Value: "refused", Text: "Bead: lines name " + first + " and " + second + "; two different beads join nothing.", At: updated})
		for _, id := range []string{first, second} {
			if ref, ok := board.Bead(id); ok {
				it.Relations = append(it.Relations, board.Relation{Kind: board.RelationRelated, To: ref, Basis: "pr_trailer"})
			}
		}
	}
	return it, true
}

// beadTrailer reads the pull request body's "Bead: <id>" lines: the WHOLE
// line at column 0; only a trailing CR or trailing spaces are ignored
// (ruling C). A line with leading spaces does not join. A line inside a
// fenced code block is read like any other line. It returns the first two distinct bead ids named, in body
// order; ids that are not bead id shapes are not named.
func beadTrailer(body string) (string, string) {
	return boardcontract.BeadTrailer(body)
}

func (m githubMapper) issue(slug string, is ghIssue) (board.Item, bool) {
	owner, name, _ := strings.Cut(slug, "/")
	ref, ok := board.ForgeItem("github.com", owner, name, is.Number)
	if !ok {
		return board.Item{}, false
	}
	updated, _ := time.Parse(time.RFC3339, is.UpdatedAt)
	it := board.Item{
		Ref:        ref,
		Title:      is.Title,
		Owner:      board.Owner{Kind: board.OwnerNone},
		WaitsOn:    []board.Owner{},
		Relations:  []board.Relation{},
		UpdatedAt:  updated,
		Structural: true,
		Evidence:   []board.Evidence{{Field: "type", Value: board.ForgeIssue, Text: "issue #" + strconv.Itoa(is.Number), At: updated, URL: httpsGitHubURL(is.URL)}},
	}
	if is.CreatedAt != "" {
		if created, err := time.Parse(time.RFC3339, is.CreatedAt); err == nil {
			it.Evidence = append(it.Evidence, board.Evidence{Field: "createdAt", Value: is.CreatedAt, At: created})
		}
	}
	if is.ClosedAt != "" {
		closed, _ := time.Parse(time.RFC3339, is.ClosedAt)
		it.State = board.StateDone
		it.Reason = board.Reason{Field: "closedAt", Text: "issue closed", Since: closed}
	} else if a := is.Assignees.Nodes; len(a) > 0 {
		it.Owner = m.owner(a[0].Login)
		it.State = board.StateQueued
		it.Reason = board.Reason{Field: "assignees", Text: "issue assigned"}
	} else {
		it.State = board.StateOpenUnowned
		it.Reason = board.Reason{Field: "assignees", Text: "issue open, no assignee"}
	}
	if body := is.Body; body != "" {
		if len(body) > maxBodyBytes {
			body = body[:maxBodyBytes]
		}
		if sentence := board.Sentence(body); sentence != "" {
			it.Evidence = append(it.Evidence, board.Evidence{Field: board.FieldSummary, Text: sentence, At: updated})
		}
	}
	for _, tok := range board.BeadTokens(is.Title) {
		it.Mentions = append(it.Mentions, board.Mention{Token: tok, Basis: "title mention"})
	}
	return it, true
}

// oldestTime is the earliest of the RFC 3339 times, zero for none.
func oldestTime(times []string) time.Time {
	var oldest time.Time
	for _, v := range times {
		if t, err := time.Parse(time.RFC3339, v); err == nil && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
		}
	}
	return oldest
}
