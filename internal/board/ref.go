package board

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/avivsinai/agent-message-queue/internal/boardcontract"
	"github.com/avivsinai/agent-message-queue/internal/format"
)

// Ref kinds. Every ref in the board is built by one constructor below; no
// source formats a ref string.
const (
	RefBead       = "bead"
	RefForge      = "forge"
	RefObligation = "amq-obligation"
	RefAMQThread  = "amq-thread"
	RefAMQMessage = "amq-message"
	RefBranch     = "branch"
	RefExternal   = "ext"
)

// beadTokenRe finds candidate bead ids in free text (design 4.2). A token is
// a bead ref only when it is a verified member of the bead vocabulary.
var beadTokenRe = regexp.MustCompile(`[a-z][a-z0-9-]*-[0-9a-z]+(?:\.[0-9]+)*`)

// forgeURLRe finds GitHub pull request and issue URLs in free text.
var forgeURLRe = regexp.MustCompile(`https://(github\.com)/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/(?:pull|issues)/([0-9]+)`)

// Forge item types, carried as evidence field "type": PRs and issues share
// one number space, so the type is display and action data, not identity.
const (
	ForgePullRequest = "pull_request"
	ForgeIssue       = "issue"
)

// ForgeType returns an item's forge type from its evidence.
func ForgeType(it Item) string {
	for _, e := range it.Evidence {
		if e.Field == "type" {
			return e.Value
		}
	}
	return ""
}

// Bead builds bead:<id>. The shape check is necessary, not sufficient: the
// link step also requires vocabulary membership.
func Bead(id string) (Ref, bool) {
	if !boardcontract.IsBeadID(id) {
		return Ref{}, false
	}
	return Ref{Kind: RefBead, ID: id}, true
}

// bareBeadItemID returns the bare bead item id from a fully-qualified beads
// alias of the form beads:<namespace>:<item-id>. The namespace is a path and
// never contains a colon, so the item id is the trailing component. ok is false
// for non-beads aliases and for a trailing component that is not a bead id.
func bareBeadItemID(alias string) (string, bool) {
	if !strings.HasPrefix(alias, "beads:") {
		return "", false
	}
	bare := alias[strings.LastIndex(alias, ":")+1:]
	if !boardcontract.IsBeadID(bare) {
		return "", false
	}
	return bare, true
}

// ForgeItem builds forge:<host>/<owner>/<repo>#<n>. Pull requests and issues
// share one number space per repository.
func ForgeItem(host, owner, repo string, n int) (Ref, bool) {
	host, owner, repo = strings.ToLower(host), strings.ToLower(owner), strings.ToLower(repo)
	if n <= 0 || !boardcontract.IsForgeName(host) || !boardcontract.IsForgeName(owner) || !boardcontract.IsForgeName(repo) {
		return Ref{}, false
	}
	return Ref{Kind: RefForge, ID: host + "/" + owner + "/" + repo + "#" + strconv.Itoa(n)}, true
}

// Obligation builds amq-obligation:<key> from a thread open key.
func Obligation(key string) (Ref, bool) {
	if key == "" || len(key) > 512 || hasControl(key) {
		return Ref{}, false
	}
	return Ref{Kind: RefObligation, ID: key}, true
}

// AMQMessage builds amq-message:<key> from a logical message key. It names
// one ask as related context; it is never a work identity.
func AMQMessage(key string) (Ref, bool) {
	if key == "" || len(key) > 512 || hasControl(key) {
		return Ref{}, false
	}
	return Ref{Kind: RefAMQMessage, ID: key}, true
}

// AMQThread builds amq-thread:<session>/<thread>, the key that groups
// obligations of one session and thread as related (never as the same work:
// a p2p thread holds unrelated requests). Session names hold no "/".
func AMQThread(session, thread string) (Ref, bool) {
	if session == "" || strings.Contains(session, "/") || thread == "" || len(thread) > 256 || hasControl(session+thread) {
		return Ref{}, false
	}
	return Ref{Kind: RefAMQThread, ID: session + "/" + thread}, true
}

// Branch builds branch:<host>/<owner>/<repo>:<name>. A branch is never a
// work identity; it is a related reference only.
func Branch(host, owner, repo, name string) (Ref, bool) {
	host, owner, repo = strings.ToLower(host), strings.ToLower(owner), strings.ToLower(repo)
	if !boardcontract.IsForgeName(host) || !boardcontract.IsForgeName(owner) || !boardcontract.IsForgeName(repo) ||
		name == "" || len(name) > 255 || hasControl(name) || strings.ContainsAny(name, " ~^:?*[\\") {
		return Ref{}, false
	}
	return Ref{Kind: RefBranch, ID: host + "/" + owner + "/" + repo + ":" + name}, true
}

// External builds ext:<provider>:<id> for an item of a configured external
// provider, so no provider can pose as another source's ref.
func External(provider, id string) (Ref, bool) {
	if !providerNameRe.MatchString(provider) || id == "" || len(id) > 256 || hasControl(id) {
		return Ref{}, false
	}
	return Ref{Kind: RefExternal, ID: provider + ":" + id}, true
}

// GitHubRepoRef builds the ForgeItem of number n in a configured
// "owner/repo" GitHub repository.
func GitHubRepoRef(ownerRepo string, n int) (Ref, bool) {
	owner, repo, ok := strings.Cut(ownerRepo, "/")
	if !ok {
		return Ref{}, false
	}
	return ForgeItem("github.com", owner, repo, n)
}

// BeadTokens returns the distinct candidate bead tokens in text.
func BeadTokens(text string) []string {
	return distinct(beadTokenRe.FindAllString(strings.ToLower(text), -1))
}

// BeadCandidates lists the ids a text token may name, longest first: the
// token and each prefix cut at a hyphen, so the branch feat/demo-a1b-parser
// can name bead demo-a1b. Only vocabulary members become refs.
func BeadCandidates(token string) []string {
	var out []string
	for t := token; boardcontract.IsBeadID(t); {
		out = append(out, t)
		i := strings.LastIndexByte(t, '-')
		if i <= 0 {
			break
		}
		t = t[:i]
	}
	return out
}

// forgeShortRe finds the short form of a GitHub pull request or issue in
// free text: owner/repo#N. A bare #N names no repository and is no ref.
var forgeShortRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)#([0-9]+)\b`)

// forgeShortRefs returns the forge refs that text names as owner/repo#N.
func forgeShortRefs(text string) []Ref {
	var refs []Ref
	for _, m := range forgeShortRe.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(m[3])
		if err != nil {
			continue
		}
		if ref, ok := ForgeItem("github.com", m[1], m[2], n); ok && !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	return refs
}

// ForgeURLRefs returns the forge refs of GitHub URLs in text.
func ForgeURLRefs(text string) []Ref {
	var refs []Ref
	seen := map[Ref]bool{}
	for _, m := range forgeURLRe.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(m[4])
		if err != nil {
			continue
		}
		if ref, ok := ForgeItem(m[1], m[2], m[3], n); ok && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return refs
}

func distinct(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			// A token can be a short slice of an entire lowercased message.
			out = append(out, strings.Clone(s))
		}
	}
	return out
}

// HasControl reports whether s is invalid UTF-8 or holds a control character (see isControl).
func HasControl(s string) bool { return hasControl(s) }

func hasControl(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if isControl(r) {
			return true
		}
	}
	return false
}

// isControl is the exact-validation control rule, format.IsControl.
func isControl(r rune) bool { return format.IsControl(r) }

// isDisplayControl adds invisible formatting characters only to display
// cleanup. Exact paths and references keep the narrower validation above.
func isDisplayControl(r rune) bool {
	if isControl(r) || format.IsBidiControl(r) {
		return true
	}
	switch r {
	case '\u200b', '\u2060', '\ufeff':
		return true
	}
	return r >= 0xe0000 && r <= 0xe007f
}
