package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
)

const (
	// followedTimeout bounds all commands of one read together, because the
	// read holds the watch loop.
	followedTimeout   = 10 * time.Second
	followedMaxOutput = 4 << 20
	// followedCloseSlack widens the closed search, whose index can lag.
	followedCloseSlack = time.Hour
)

// followedQuery asks for no title, body or excerpt, so no text written by
// others can reach a notice, the state file or a log. An issue's timeline can
// use the fragment ended too, because ClosedEvent is in both timeline unions.
const followedQuery = `query BoardFollowed($open: String!, $closed: String!) {
  viewer { id login }
  open: search(type: ISSUE, first: 50, query: $open) { ...found }
  closed: search(type: ISSUE, first: 50, query: $closed) { ...found }
}
fragment found on SearchResultItemConnection {
  issueCount
  pageInfo { hasNextPage }
  nodes {
    __typename
    ... on Issue { id number state stateReason createdAt updatedAt closedAt repository { nameWithOwner visibility }
      comments(last: 20) { ...replies }
      timelineItems(last: 1, itemTypes: [CLOSED_EVENT]) { nodes { ...ended } } }
    ... on PullRequest { id number state createdAt updatedAt closedAt repository { nameWithOwner visibility }
      comments(last: 20) { ...replies }
      reviews(last: 20) { pageInfo { hasPreviousPage } nodes { id url state submittedAt author { __typename login } } }
      timelineItems(last: 2, itemTypes: [MERGED_EVENT, CLOSED_EVENT]) { nodes { ...ended } } }
  }
}
fragment replies on IssueCommentConnection { pageInfo { hasPreviousPage } nodes { id url createdAt author { __typename login } } }
fragment ended on PullRequestTimelineItems {
  __typename
  ... on MergedEvent { id createdAt actor { __typename login } }
  ... on ClosedEvent { id createdAt actor { __typename login } }
}`

// followedSearch excludes at most maxGitHubRepos repositories, so the search
// text stays bounded; the check of each result covers every board repository.
func followedSearch(terms string, boardRepos []string) string {
	q := "author:@me is:public -user:@me " + terms + " sort:updated-desc"
	for _, r := range boardRepos[:min(len(boardRepos), maxGitHubRepos)] {
		q += " -repo:" + r
	}
	return q
}

func followedArgv(boardRepos []string, since time.Time) []string {
	closed := "is:closed closed:>=" + since.Add(-followedCloseSlack).UTC().Format(time.RFC3339)
	return []string{"gh", "api", "graphql", "--hostname", "github.com",
		"-f", "open=" + followedSearch("is:open", boardRepos),
		"-f", "closed=" + followedSearch(closed, boardRepos), "-f", "query=" + followedQuery}
}

// ReadFollowed reads the account's own open and recently closed items in
// public repositories outside the board, with one GitHub call. since is the
// time from which the closed ones are needed.
func (g GitHub) ReadFollowed(ctx context.Context, env board.Env, since time.Time) board.FollowedRead {
	ctx, cancel := context.WithTimeout(ctx, followedTimeout)
	defer cancel()
	if _, err := env.LookPath("gh"); err != nil {
		return board.FollowedRead{Err: "gh not on PATH"}
	}
	repos, _, _, err := g.repositorySet(ctx, env)
	if err != nil {
		// The board's own repository would look like an outside one.
		return board.FollowedRead{Err: board.PublicCommandDetail("board repositories unknown", err)}
	}
	out, err := env.Run.RunLimited(ctx, env.Dir, followedArgv(repos, since), followedMaxOutput)
	if err != nil {
		return board.FollowedRead{Err: board.PublicCommandDetail("gh api graphql failed", err)}
	}
	read, err := buildFollowed(out, repos)
	if err != nil {
		return board.FollowedRead{Err: err.Error()}
	}
	return read
}

type ghActor struct {
	Type  string `json:"__typename"`
	Login string `json:"login"`
}

type ghFollowedEvent struct {
	Type        string    `json:"__typename"`
	ID          string    `json:"id"`
	URL         string    `json:"url"`
	State       string    `json:"state"`
	CreatedAt   time.Time `json:"createdAt"`
	SubmittedAt time.Time `json:"submittedAt"`
	Author      *ghActor  `json:"author"`
	Actor       *ghActor  `json:"actor"`
}

type ghFollowedList[T any] struct {
	IssueCount int                                         `json:"issueCount"`
	PageInfo   struct{ HasNextPage, HasPreviousPage bool } `json:"pageInfo"`
	Nodes      []T                                         `json:"nodes"`
}

type ghFollowedItem struct {
	Type        string                                     `json:"__typename"`
	ID          string                                     `json:"id"`
	Number      int                                        `json:"number"`
	State       string                                     `json:"state"`
	StateReason string                                     `json:"stateReason"`
	CreatedAt   time.Time                                  `json:"createdAt"`
	UpdatedAt   time.Time                                  `json:"updatedAt"`
	ClosedAt    time.Time                                  `json:"closedAt"`
	Repository  struct{ NameWithOwner, Visibility string } `json:"repository"`
	Comments    ghFollowedList[ghFollowedEvent]            `json:"comments"`
	Reviews     ghFollowedList[ghFollowedEvent]            `json:"reviews"`
	Timeline    ghFollowedList[ghFollowedEvent]            `json:"timelineItems"`
}

// followedCutAt is the oldest update a cut list reaches, zero for a complete
// one. Both searches run newest update first, and a reply, a review and a
// close each update the item, so nothing newer than this time is left out.
func followedCutAt(s *ghFollowedList[ghFollowedItem]) time.Time {
	var oldest time.Time
	if s.PageInfo.HasNextPage {
		for _, n := range s.Nodes {
			if oldest.IsZero() || n.UpdatedAt.Before(oldest) {
				oldest = n.UpdatedAt
			}
		}
	}
	return oldest
}

var (
	errFollowedAnswer = errors.New("GitHub answer not accepted")
	followedLoginRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)
	followedAnchorRe  = regexp.MustCompile(`^#(?:issuecomment|pullrequestreview)-[0-9]+$`)
)

// buildFollowed accepts a whole answer or none of it: an error, a missing
// search or a record without identity never reads as "no news".
func buildFollowed(raw []byte, boardRepos []string) (board.FollowedRead, error) {
	var r struct {
		Data struct {
			Viewer       struct{ ID, Login string }
			Open, Closed *ghFollowedList[ghFollowedItem]
		} `json:"data"`
		Errors []json.RawMessage `json:"errors"`
	}
	d := &r.Data
	if json.Unmarshal(raw, &r) != nil || len(r.Errors) > 0 || d.Viewer.ID == "" || d.Viewer.Login == "" || d.Open == nil || d.Closed == nil {
		return board.FollowedRead{}, errFollowedAnswer
	}
	read := board.FollowedRead{Viewer: d.Viewer.ID, BoardRepos: boardRepos, OpenTotal: d.Open.IssueCount, OpenCutAt: followedCutAt(d.Open), ClosedCutAt: followedCutAt(d.Closed)}
	seen := map[string]bool{}
	for _, n := range slices.Concat(d.Open.Nodes, d.Closed.Nodes) {
		repo := strings.ToLower(n.Repository.NameWithOwner)
		owner, _, _ := strings.Cut(repo, "/")
		if n.Repository.Visibility != "PUBLIC" || strings.EqualFold(owner, d.Viewer.Login) || slices.Contains(boardRepos, repo) || seen[n.ID] {
			continue
		}
		it, ok := n.followed(d.Viewer.Login)
		if !ok {
			return board.FollowedRead{}, errFollowedAnswer
		}
		seen[n.ID] = true
		read.Items = append(read.Items, it)
	}
	return read, nil
}

func (n ghFollowedItem) followed(viewer string) (board.FollowedItem, bool) {
	kind := map[string]string{"Issue": "issues", "PullRequest": "pull"}[n.Type]
	if kind == "" || n.ID == "" || n.Number <= 0 || n.UpdatedAt.IsZero() || !boardcontract.IsRepoSlug(n.Repository.NameWithOwner) {
		return board.FollowedItem{}, false
	}
	it := board.FollowedItem{ID: n.ID, Repo: n.Repository.NameWithOwner, Number: n.Number, PullRequest: kind == "pull", CreatedAt: n.CreatedAt,
		RepliesCut: n.Comments.PageInfo.HasPreviousPage, ReviewsCut: n.Reviews.PageInfo.HasPreviousPage}
	link := fmt.Sprintf("https://github.com/%s/%s/%d", it.Repo, kind, it.Number)
	event := func(e ghFollowedEvent, what string, at time.Time, by *ghActor) (board.FollowedEvent, bool) {
		out := board.FollowedEvent{ID: e.ID, What: what, At: at, URL: link}
		if by != nil {
			out.Bot, out.Own = by.Type == "Bot", strings.EqualFold(by.Login, viewer)
			if followedLoginRe.MatchString(by.Login) {
				out.Who = by.Login
			}
		}
		if anchor, ok := strings.CutPrefix(e.URL, link); ok && followedAnchorRe.MatchString(anchor) {
			out.URL = e.URL
		}
		return out, e.ID != "" && !at.IsZero()
	}
	for _, c := range n.Comments.Nodes {
		e, ok := event(c, "Reply", c.CreatedAt, c.Author)
		if !ok {
			return board.FollowedItem{}, false
		}
		it.Replies = append(it.Replies, e)
	}
	for _, rv := range n.Reviews.Nodes {
		if rv.State == "PENDING" || rv.SubmittedAt.IsZero() {
			// A draft: only its author sees it, and it is not submitted.
			continue
		}
		e, ok := event(rv, "Review", rv.SubmittedAt, rv.Author)
		if !ok {
			return board.FollowedItem{}, false
		}
		e.Detail = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "changes requested", "COMMENTED": "comment", "DISMISSED": "dismissed"}[rv.State]
		it.Reviews = append(it.Reviews, e)
	}
	if n.State == "OPEN" {
		return it, true
	}
	what, eventType := "Closed", "ClosedEvent"
	if n.State == "MERGED" {
		what, eventType = "Merged", "MergedEvent"
	}
	// An end without its event still has one identity: the time it ended.
	end := ghFollowedEvent{ID: "closed@" + n.ClosedAt.UTC().Format(time.RFC3339), CreatedAt: n.ClosedAt}
	for _, e := range n.Timeline.Nodes {
		if e.Type == eventType {
			end = e
		}
	}
	e, ok := event(end, what, end.CreatedAt, end.Actor)
	if what == "Closed" {
		e.Detail = map[string]string{"COMPLETED": "completed", "NOT_PLANNED": "not planned", "DUPLICATE": "duplicate"}[n.StateReason]
	}
	it.Ended = &e
	return it, ok
}
