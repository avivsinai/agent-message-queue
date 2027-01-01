package source

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
)

type followedRunner struct {
	answer string
	origin error
	gh     [][]string
	ends   []time.Time
}

func (r *followedRunner) Run(ctx context.Context, _ string, argv []string) ([]byte, error) {
	end, _ := ctx.Deadline()
	r.ends = append(r.ends, end)
	if argv[0] == "git" {
		return nil, r.origin
	}
	r.gh = append(r.gh, argv)
	return []byte(r.answer), nil
}

func (r *followedRunner) RunLimited(ctx context.Context, dir string, argv []string, _ int) ([]byte, error) {
	return r.Run(ctx, dir, argv)
}

func readFollowedFixture(r *followedRunner, repos ...string) board.FollowedRead {
	env := board.Env{Run: r, LookPath: func(string) (string, error) { return "gh", nil }}
	return GitHub{Repos: repos}.ReadFollowed(context.Background(), env, time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC))
}

var followedNoOrigin = exitcode.WithExitCode(gitNoSuchRemote, errors.New("no origin"))

func followedAnswer(open, closed string) string {
	return `{"data":{"viewer":{"id":"U_me","login":"me"},"open":` + open + `,"closed":` + closed + `}}`
}

func followedNode(kind, id, repo, visibility, rest string) string {
	return fmt.Sprintf(`{"__typename":%q,"id":%q,"number":7,"title":"Fix widget","state":"OPEN","createdAt":"2026-01-01T00:00:00Z","updatedAt":"2026-01-02T10:00:00Z","repository":{"nameWithOwner":%q,"visibility":%q}%s}`, kind, id, repo, visibility, rest)
}

func TestReadFollowedKeepsOnlyPublicItemsOutsideTheBoard(t *testing.T) {
	answer := followedAnswer(`{"nodes":[`+strings.Join([]string{
		followedNode("Issue", "I_public", "Other/Tool", "PUBLIC", ""),
		followedNode("Issue", "I_private", "other/secret", "PRIVATE", ""),
		followedNode("Issue", "I_internal", "other/internal", "INTERNAL", ""),
		followedNode("Issue", "I_own", "Me/mine", "PUBLIC", ""),
		followedNode("Issue", "I_board", "Team/Board", "PUBLIC", ""),
	}, ",")+`]}`, `{"nodes":[]}`)
	r := &followedRunner{origin: followedNoOrigin, answer: answer}
	read := readFollowedFixture(r, "team/board")
	if read.Err != "" || len(read.Items) != 1 || read.Items[0].ID != "I_public" {
		t.Fatalf("items = %+v, err = %q; want only the public outside item", read.Items, read.Err)
	}
	// With explicit FollowPrivate opt-in, private and internal outside items are included.
	rPriv := &followedRunner{origin: followedNoOrigin, answer: answer}
	env := board.Env{Run: rPriv, LookPath: func(string) (string, error) { return "gh", nil }}
	privRead := GitHub{Repos: []string{"team/board"}, FollowPrivate: true}.ReadFollowed(context.Background(), env, time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC))
	if privRead.Err != "" || len(privRead.Items) != 3 || !privRead.IncludePrivate {
		t.Fatalf("private opt-in items = %+v, err = %q; want 3 outside items", privRead.Items, privRead.Err)
	}
	if !privRead.Items[1].Private || !privRead.Items[2].Private || privRead.Items[0].Private {
		t.Fatalf("private flags = %v, %v, %v", privRead.Items[0].Private, privRead.Items[1].Private, privRead.Items[2].Private)
	}
	for _, arg := range rPriv.gh[0] {
		if strings.HasPrefix(arg, "open=") && strings.Contains(arg, "is:public") {
			t.Errorf("private opt-in search still restricts to is:public: %s", arg)
		}
	}
}

func TestReadFollowedEvents(t *testing.T) {
	node := followedNode("PullRequest", "PR_1", "other/tool", "PUBLIC", `,
	"comments":{"pageInfo":{"hasPreviousPage":true},"nodes":[
	  {"id":"C1","url":"https://github.com/other/tool/pull/7#issuecomment-1","createdAt":"2026-01-02T09:00:00Z","author":null},
	  {"id":"C2","url":"https://evil.example/x","createdAt":"2026-01-02T09:01:00Z","author":{"__typename":"Bot","login":"ci"}}]},
	"reviews":{"nodes":[
	  {"id":"R1","url":"https://github.com/other/tool/pull/7#pullrequestreview-2","state":"APPROVED","submittedAt":"2026-01-02T09:02:00Z","author":{"__typename":"User","login":"ann"}},
	  {"id":"R2","url":"https://github.com/other/tool/pull/7#pullrequestreview-3","state":"PENDING","submittedAt":null,"author":{"__typename":"User","login":"me"}}]},
	"commits":{"nodes":[{"commit":{"oid":"abc1234567890","statusCheckRollup":{"state":"FAILURE"}}}]}`)
	pending := followedNode("PullRequest", "PR_pending", "other/tool", "PUBLIC", `,
	"commits":{"nodes":[{"commit":{"oid":"def9876543210","statusCheckRollup":{"state":"PENDING"}}}]}`)
	merged := strings.Replace(followedNode("PullRequest", "PR_2", "other/tool", "PUBLIC", `,"closedAt":"2026-01-02T10:00:00Z",
	"commits":{"nodes":[{"commit":{"oid":"fedcba9876543","committedDate":"2026-01-02T09:50:00Z","statusCheckRollup":{"state":"SUCCESS"}}}]},
	"timelineItems":{"nodes":[{"__typename":"MergedEvent","id":"M1","createdAt":"2026-01-02T10:00:00Z","actor":{"__typename":"User","login":"ann"}},{"__typename":"ClosedEvent","id":"X1","createdAt":"2026-01-02T10:00:00Z","actor":null}]}`), `"OPEN"`, `"MERGED"`, 1)
	read := readFollowedFixture(&followedRunner{origin: followedNoOrigin, answer: followedAnswer(`{"issueCount":60,"pageInfo":{"hasNextPage":true},"nodes":[`+node+`,`+pending+`]}`, `{"nodes":[`+merged+`]}`)})
	if read.Err != "" || len(read.Items) != 3 {
		t.Fatalf("read = %+v", read)
	}
	pr, link := read.Items[0], "https://github.com/other/tool/pull/7"
	if pr.Title != "Fix widget" || pr.URL != link {
		t.Errorf("title/url = %q, %q", pr.Title, pr.URL)
	}
	if len(pr.Replies) != 2 || !pr.RepliesCut || pr.Replies[0].Who != "" || pr.Replies[0].URL != link+"#issuecomment-1" || !pr.Replies[1].Bot || pr.Replies[1].URL != link {
		t.Errorf("replies = %+v", pr.Replies)
	}
	if len(pr.Reviews) != 1 || pr.Reviews[0].ID != "R1" || pr.Reviews[0].Detail != "approved" {
		t.Errorf("reviews = %+v; want the submitted one, not the draft", pr.Reviews)
	}
	if pr.Check == nil || pr.Check.ID != "check:abc1234567890:failed" || pr.Check.What != "Checks failed" || pr.Check.Detail != "abc1234" || pr.Check.URL != link+"/checks" {
		t.Errorf("check = %+v", pr.Check)
	}
	if read.Items[1].Check != nil {
		t.Errorf("pending PR should have nil Check, got %+v", read.Items[1].Check)
	}
	if end := read.Items[2].Ended; end == nil || end.What != "Merged" || end.ID != "M1" || end.Who != "ann" {
		t.Errorf("end = %+v", end)
	}
	if chk := read.Items[2].Check; chk == nil || chk.ID != "check:fedcba9876543:passed" || chk.What != "Checks passed" || chk.At.IsZero() {
		t.Errorf("merged PR check = %+v; want final check preserved on merged PR", chk)
	}
	if !read.OpenCutAt.Equal(time.Date(2026, 1, 2, 10, 0, 0, 0, time.UTC)) || !read.ClosedCutAt.IsZero() || read.OpenTotal != 60 || read.OpenCut != 58 {
		t.Errorf("coverage = %+v", read)
	}
}

func TestReadFollowedQueryIsBoundedAndAsksForNoText(t *testing.T) {
	repos := make([]string, 300)
	for i := range repos {
		repos[i] = fmt.Sprintf("team/repository-%d", i)
	}
	r := &followedRunner{origin: followedNoOrigin, answer: followedAnswer(`{"nodes":[`+followedNode("Issue", "I_board", "team/repository-299", "PUBLIC", "")+`]}`, `{"nodes":[]}`)}
	if read := readFollowedFixture(r, repos...); read.Err != "" || len(read.Items) != 0 {
		t.Fatalf("a board repository past the search bound was followed: %+v", read)
	}
	if len(r.gh) != 1 {
		t.Fatalf("GitHub calls = %d, want 1", len(r.gh))
	}
	if end := r.ends[0]; end.IsZero() || time.Until(end) > 10*time.Second || slices.ContainsFunc(r.ends, func(e time.Time) bool { return !e.Equal(end) }) {
		t.Fatalf("commands end at %v; want one limit of ten seconds for all of them", r.ends)
	}
	for _, arg := range r.gh[0] {
		if strings.Count(arg, "-repo:") > maxGitHubRepos {
			t.Errorf("search names %d repositories", strings.Count(arg, "-repo:"))
		}
		if search, ok := strings.CutPrefix(arg, "query="); ok && strings.Contains(strings.ToLower(search), "body") {
			t.Error("the query asks for comment or issue body text")
		}
		if strings.HasPrefix(arg, "open=") && !strings.Contains(arg, "is:public") {
			t.Errorf("search is not limited to public repositories: %s", arg)
		}
	}
}

func TestReadFollowedFailsWhole(t *testing.T) {
	valid := followedAnswer(`{"nodes":[]}`, `{"nodes":[]}`)
	for name, r := range map[string]*followedRunner{
		"GraphQL error":    {origin: followedNoOrigin, answer: strings.TrimSuffix(valid, "}") + `,"errors":[{"message":"private words"}]}`},
		"missing search":   {origin: followedNoOrigin, answer: `{"data":{"viewer":{"id":"U_me","login":"me"},"open":{"nodes":[]}}}`},
		"reply without id": {origin: followedNoOrigin, answer: followedAnswer(`{"nodes":[`+followedNode("Issue", "I", "o/r", "PUBLIC", `,"comments":{"nodes":[{"createdAt":"2026-01-02T09:00:00Z"}]}`)+`]}`, `{"nodes":[]}`)},
		"origin not read":  {origin: errors.New("git: busy"), answer: valid},
	} {
		read := readFollowedFixture(r)
		if read.Err == "" || len(read.Items) != 0 || strings.Contains(read.Err, "private words") {
			t.Errorf("%s: read = %+v; want a failed read with a fixed reason", name, read)
		}
	}
}
