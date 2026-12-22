package dispatch

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// DispatchPR is fresh evidence for a single pull request, including its merge commit.
type DispatchPR struct {
	Number               int
	Linked               bool // The card reference or the current PR body links the item.
	Repo, State, Commit  string
	Origin, Head, Base   string
	MergedAt             time.Time
	Additions, Deletions int
}

type dispatchPRRow struct {
	Number                                         int
	Body, State, HeadRefOid, BaseRefName, MergedAt string
	Additions, Deletions                           int
	MergeCommit                                    *struct{ OID string }
}

// ReadDispatchPR resolves the project origin and checks the exact linked pull request.
// Search results are candidates; only an exact Bead trailer establishes a link.
func ReadDispatchPR(run func([]string) ([]byte, error), readOrigin func() (string, error), item, external string, requested int, finish bool) (DispatchPR, error) {
	var result DispatchPR
	linked := 0
	if value, ok := strings.CutPrefix(external, "gh-"); ok {
		n, err := strconv.Atoi(value)
		if err != nil || n <= 0 {
			return result, fmt.Errorf("invalid GitHub reference %q", external)
		}
		linked = n
	}
	cardLinked := linked != 0
	if requested > 0 && linked > 0 && linked != requested {
		return result, fmt.Errorf("PR #%d conflicts with the linked PR #%d", requested, linked)
	}
	bead := boardcontract.IsBeadID(item)
	if requested == 0 && linked == 0 && !bead {
		return result, nil
	}
	originRaw, err := readOrigin()
	if err != nil {
		return result, err
	}
	origin := strings.TrimSpace(originRaw)
	repo, ok := boardcontract.GitHubRemoteRepo(origin)
	if !ok {
		return result, fmt.Errorf("origin does not identify a GitHub repository")
	}
	var multipleLinks bool
	if bead && linked == 0 {
		raw, err := run([]string{"gh", "pr", "list", "--repo", repo, "--state", "all", "--search", fmt.Sprintf("in:body \"%s\"", item), "--limit", "101", "--json", "number,state,body"})
		if err != nil {
			return result, err
		}
		var candidates []dispatchPRRow
		if err = json.Unmarshal(raw, &candidates); err != nil {
			return result, err
		}
		if candidates == nil {
			return result, fmt.Errorf("unreadable GitHub search response")
		}
		if len(candidates) > 100 {
			return result, fmt.Errorf("PR search is incomplete; resolve the card's external reference")
		}
		matches := make(map[int]bool)
		ambiguous := false
		for _, row := range candidates {
			a, b := boardcontract.BeadTrailer(row.Body)
			if a != item && b != item {
				continue
			}
			matches[row.Number] = true
			linked = row.Number
			ambiguous = ambiguous || b != ""
		}
		multipleLinks = len(matches) > 1
		if ambiguous || multipleLinks && (!finish || !matches[requested] || requested == 0) {
			return result, ambiguousPRError(item, candidates, matches, requested)
		}
		if multipleLinks {
			linked = requested
		}
	}
	if requested != 0 {
		if linked != 0 && linked != requested {
			return result, fmt.Errorf("requested PR conflicts with linked PR #%d", linked)
		}
		linked = requested
	}
	if linked == 0 {
		return result, nil
	}
	raw, err := run([]string{"gh", "pr", "view", strconv.Itoa(linked), "--repo", repo, "--json", "number,state,body,mergeCommit,headRefOid,baseRefName,mergedAt,additions,deletions"})
	if err != nil {
		return result, err
	}
	var row dispatchPRRow
	if err = json.Unmarshal(raw, &row); err != nil {
		return result, err
	}
	if row.Number != linked || (row.State != "OPEN" && row.State != "CLOSED" && row.State != "MERGED") {
		return result, fmt.Errorf("unexpected evidence for %s#%d", repo, linked)
	}
	trailer, other := boardcontract.BeadTrailer(row.Body)
	if trailer != "" && (trailer != item || other != "") {
		return result, fmt.Errorf("PR #%d names a different or ambiguous item", linked)
	}
	// A finish that selects among several links relies on the selected PR's
	// current trailer. Search alone cannot establish that it still names the item.
	if multipleLinks && trailer != item {
		return result, fmt.Errorf("PR #%d no longer names %s", linked, item)
	}
	result = DispatchPR{Number: linked, Linked: cardLinked || trailer == item, Repo: repo, State: row.State, Origin: origin, Head: row.HeadRefOid, Base: row.BaseRefName, Additions: row.Additions, Deletions: row.Deletions}
	if row.State == "MERGED" {
		if row.MergeCommit == nil || !format.IsValidCommitOID(row.MergeCommit.OID) {
			return result, fmt.Errorf("missing merge commit for %s#%d", repo, linked)
		}
		result.Commit = row.MergeCommit.OID
		mergedAt, err := time.Parse(time.RFC3339, row.MergedAt)
		if err != nil {
			return result, fmt.Errorf("missing or invalid merge time for %s#%d", repo, linked)
		}
		result.MergedAt = mergedAt
	}
	return result, nil
}

func ambiguousPRError(item string, candidates []dispatchPRRow, matches map[int]bool, requested int) error {
	states := make(map[int]string)
	for _, row := range candidates {
		if matches[row.Number] {
			states[row.Number] = strings.ToLower(row.State)
		}
	}
	numbers := make([]int, 0, len(states))
	for number := range states {
		numbers = append(numbers, number)
	}
	sort.Ints(numbers)
	links := make([]string, 0, len(numbers))
	for _, number := range numbers {
		state := states[number]
		if state == "" {
			state = "unknown"
		}
		links = append(links, fmt.Sprintf("#%d (%s)", number, state))
	}
	if requested == 0 && len(matches) == 1 {
		for number := range matches {
			requested = number
		}
	}
	remedy := fmt.Sprintf("set the card's external reference to the PR to land: bd update %s --external-ref gh-<PR>", item)
	if requested > 0 {
		remedy = fmt.Sprintf("bd update %s --external-ref gh-%d", item, requested)
	}
	return fmt.Errorf("ambiguous PR association for %s: %s; %s", item, strings.Join(links, ", "), remedy)
}
