package board

import (
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Misnested inbox wrappers and an always-visible scrim displaced the board's views.
func TestBoardPageLayout(t *testing.T) {
	t.Run("views stay inside the shell", func(t *testing.T) {
		model := boardLayoutModel(t)
		var out strings.Builder
		if err := WriteLiveHTML(&out, model); err != nil {
			t.Fatal(err)
		}
		root, err := parseBoardHTML(out.String())
		if err != nil {
			t.Fatalf("parse rendered page: %v", err)
		}
		app := boardHTMLElement(root, "id", "app")
		content := boardHTMLElement(root, "id", "content")
		if app == nil || content == nil {
			t.Fatal("rendered page lacks #app or main#content")
		}
		if got, want := len(app.children), 3; got != want {
			t.Errorf("#app has %d direct children, want %d", got, want)
		}
		for i, want := range []struct{ tag, attr, value string }{
			{"aside", "id", "sidebar"},
			{"button", "class", "scrim"},
			{"div", "class", "main-col"},
		} {
			if i >= len(app.children) {
				break
			}
			child := app.children[i]
			if child.tag != want.tag || !boardHTMLAttrHas(child, want.attr, want.value) {
				t.Errorf("#app child %d = %s %v, want %s with %s=%q", i, child.tag, child.attrs, want.tag, want.attr, want.value)
			}
		}
		for _, node := range boardHTMLDescendants(root) {
			if node.tag == "section" && (boardHTMLAttrHas(node, "class", "view") || node.attr("data-inbox-panel") != "") && !boardHTMLWithin(node, content) {
				t.Errorf("%s is outside main#content", boardHTMLNodeName(node))
			}
		}
	})

	// Regression for bead agent-message-queue-kufz: the narrow desktop Teams
	// detail panel must stack into one column with a bounded chat scroller,
	// shared .btn classes must own button colors/states and wrap cleanly, and
	// every board button (templates and JS) must use a shared board class.
	t.Run("teams detail panel stacks and buttons use shared classes", func(t *testing.T) {
		styledClasses := map[string]bool{
			"btn": true, "chip": true, "linkish": true, "scrim": true,
			"picker-more": true, "team-org-card-open": true, "team-org-name-toggle": true,
		}
		templates, err := filepath.Glob(filepath.Join("web", "views", "*.html"))
		if err != nil {
			t.Fatal(err)
		}
		templates = append(templates, filepath.Join("web", "page.html"))
		buttonRe := regexp.MustCompile(`<button\b([^>]*)>`)
		classRe := regexp.MustCompile(`class="([^"]*)"`)
		tplExprRe := regexp.MustCompile(`\{\{[^}]*\}\}`)
		for _, path := range templates {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, match := range buttonRe.FindAllStringSubmatch(string(raw), -1) {
				cm := classRe.FindStringSubmatch(match[1])
				ok := false
				if len(cm) == 2 {
					clean := tplExprRe.ReplaceAllString(cm[1], " ")
					for _, cls := range strings.Fields(clean) {
						if styledClasses[cls] {
							ok = true
							break
						}
					}
				}
				if !ok {
					t.Errorf("%s has <button> without shared board class: %s", path, match[0])
				}
			}
		}

		// Verify JS-constructed buttons in web/*.js assign a shared class.
		scripts, err := filepath.Glob(filepath.Join("web", "*.js"))
		if err != nil {
			t.Fatal(err)
		}
		jsBtnRe := regexp.MustCompile(`(?:var\s+)?(\w+)\s*=\s*document\.createElement\("button"\)`)
		jsStringRe := regexp.MustCompile(`"([^"]*)"`)
		jsButtonCount := 0
		for _, path := range scripts {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			src := string(raw)
			for _, idx := range jsBtnRe.FindAllStringSubmatchIndex(src, -1) {
				jsButtonCount++
				varName := src[idx[2]:idx[3]]
				windowEnd := idx[1] + 400
				if windowEnd > len(src) {
					windowEnd = len(src)
				}
				assignRe := regexp.MustCompile(regexp.QuoteMeta(varName) + `\.className\s*=\s*([^;]+);`)
				am := assignRe.FindStringSubmatch(src[idx[1]:windowEnd])
				if len(am) != 2 {
					t.Errorf("%s creates button %q without assigning className", path, varName)
					continue
				}
				rhs := am[1]
				if q := strings.IndexByte(rhs, '?'); q >= 0 {
					rhs = rhs[q+1:]
				}
				literals := jsStringRe.FindAllStringSubmatch(rhs, -1)
				if len(literals) == 0 {
					t.Errorf("%s button %q className has no string literal: %s", path, varName, am[1])
					continue
				}
				for _, lit := range literals {
					ok := false
					for _, cls := range strings.Fields(lit[1]) {
						if styledClasses[cls] {
							ok = true
							break
						}
					}
					if !ok {
						t.Errorf("%s button %q assigns unstyled className %q", path, varName, lit[1])
					}
				}
			}
		}
		if jsButtonCount == 0 {
			t.Fatal("expected JS-constructed buttons in web/*.js")
		}

		// Parse the combined board CSS in cascade order so later overrides win.
		rules := parseBoardCSS(pageCSS)
		checkProp := func(media, selector, prop, want string) {
			t.Helper()
			got := rules.get(media, selector, prop)
			if got != want {
				t.Errorf("CSS (%q) %s { %s } = %q, want %q", media, selector, prop, got, want)
			}
		}
		checkProp("", ".team-detail .team-body", "grid-template-columns", "minmax(0, 1fr)")
		if got := rules.get("", ".team-detail .team-thread", "height"); !strings.HasPrefix(got, "clamp(") {
			t.Errorf(".team-detail .team-thread height = %q, want clamp(...)", got)
		}
		checkProp("", ".team-detail .team-chat", "overflow-y", "auto")
		if got := rules.get("", ".team-detail .team-chat", "overflow"); got == "visible" {
			t.Errorf(".team-detail .team-chat overflow = %q, must stay scrollable", got)
		}
		checkProp("", ".btn", "white-space", "normal")
		checkProp("", ".btn", "overflow-wrap", "anywhere")
		checkProp("", ".btn", "max-width", "100%")
		checkProp("", ".btn:not(:disabled):hover", "background", "var(--wash)")
		checkProp("", ".btn.primary:not(:disabled):hover", "background", "var(--teal-hover)")
		checkProp("", ".btn.ghost:not(:disabled):hover", "background", "var(--teal-wash)")
		checkProp("", ".btn:disabled", "background", "var(--subtle)")
		checkProp("", ".linkish:disabled", "color", "var(--muted)")
		checkProp("pointer:coarse", ".btn.small", "min-height", "44px")
		checkProp("max-width: 600px", ".audit-choices .btn.small", "min-height", "44px")
		checkProp("", "[data-option].is-armed:not(:disabled)", "color", "var(--accent)")

		for _, forbidden := range []string{
			".btn:hover",
			".btn.primary:hover",
			".btn.ghost:hover",
			".owner-actions > button:first-of-type",
			".owner-actions > button:first-of-type:hover",
			".audit-batch-actions [data-audit-submit]",
			".recommended-choice:not(:disabled)",
			".newteam-start",
			".newteam-cancel",
			".team-compose .composer-send",
			".team-detail:focus",
		} {
			if rules.has("", forbidden) {
				t.Errorf("forbidden CSS selector %q still present at top level", forbidden)
			}
		}
	})
}

func boardLayoutModel(t *testing.T) Model {
	t.Helper()
	waiting := requestMessage("layout-waiting", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-time.Hour))
	answeredQuestion := requestMessage("layout-answered", "question", "p2p/lead__user", "lead", []string{reservedHuman}, "owner", requestNow.Add(-3*time.Hour))
	answer := requestMessage("layout-answer", "answer", answeredQuestion.Thread, reservedHuman, []string{"lead"}, "owner", requestNow.Add(-2*time.Hour), answeredQuestion.ID)
	away := awayDecision("layout-away", requestNow.Add(-2*time.Hour))
	decided := awayDecision("layout-decided", requestNow.Add(-30*time.Minute))
	between := requestMessage("layout-between", "question", "p2p/lead__worker", "lead", []string{"worker"}, "s1", requestNow.Add(-time.Hour))
	state := requestSnapshot(waiting, answeredQuestion, answer, away, decided, between)
	state.AwayPeriods = []AwayPeriod{{StartedAt: requestNow.Add(-2 * time.Hour), Until: requestNow.Add(-time.Hour)}}
	state.Input.Results[0].Result.AMQ.Gates = []Gate{
		{Session: "owner", OpenCount: 2, OldestAgeSeconds: 60},
		{Session: "old", OpenCount: 3, OldestAgeSeconds: 30 * 24 * 3600},
	}
	state.Input.Results[0].Result.AMQ.Sessions = []SessionInfo{{Name: "owner", Path: "/base/owner"}, {Name: "old", Path: "/base/old"}}
	state.BaseRoot = t.TempDir()
	t.Setenv("HOME", t.TempDir())
	writeTeamRecordAt(t, state.BaseRoot, "alpha", "", "2026-12-01T09:00:00Z")
	model := state.Project(DefaultConfig(), requestNow, "test")
	state.fillTeam(&model)
	inbox := buildInboxHTMLPage(model, "", map[string]bool{"teams": true, "work": true})
	var awayRows, decidedRows int
	for _, row := range model.Inbox.Decided {
		if row.Away {
			awayRows++
		} else {
			decidedRows++
		}
	}
	betweenRows := len(inbox.OpenBetween) + len(inbox.RepliedBetween) + len(inbox.ClosedBetween) + len(inbox.UnknownBetween)
	if len(model.Inbox.Items) == 0 || len(model.Inbox.Answered) == 0 || awayRows == 0 || decidedRows == 0 ||
		len(model.Inbox.Mail) == 0 || model.Inbox.OldMail == nil || len(model.Inbox.OldMail.Rows) == 0 || betweenRows == 0 || len(model.TeamPage.Sessions) == 0 {
		t.Fatalf("layout fixture does not populate every panel: %+v", model.Inbox)
	}
	return model
}

type boardHTMLNode struct {
	tag      string
	attrs    map[string]string
	parent   *boardHTMLNode
	children []*boardHTMLNode
}

func (n *boardHTMLNode) attr(name string) string { return n.attrs[name] }

var boardRawTextElements = regexp.MustCompile(`(?is)(<(?:script|style)\b[^>]*>).*?(</(?:script|style)>)`)

func parseBoardHTML(source string) (*boardHTMLNode, error) {
	// Scripts and styles are not part of the shell structure.
	source = boardRawTextElements.ReplaceAllString(source, "$1$2")
	decoder := xml.NewDecoder(strings.NewReader(source))
	decoder.Strict = false
	decoder.AutoClose = xml.HTMLAutoClose
	decoder.Entity = xml.HTMLEntity
	root := &boardHTMLNode{attrs: map[string]string{}}
	current := root
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			return root, nil
		}
		if err != nil {
			return nil, err
		}
		switch token := token.(type) {
		case xml.StartElement:
			node := &boardHTMLNode{tag: token.Name.Local, attrs: map[string]string{}, parent: current}
			for _, attr := range token.Attr {
				node.attrs[attr.Name.Local] = attr.Value
			}
			current.children = append(current.children, node)
			current = node
		case xml.EndElement:
			if current == root || current.tag != token.Name.Local {
				return nil, &xml.SyntaxError{Msg: "unbalanced HTML around </" + token.Name.Local + ">", Line: 0}
			}
			current = current.parent
		}
	}
}

func boardHTMLElement(root *boardHTMLNode, attr, value string) *boardHTMLNode {
	for _, node := range boardHTMLDescendants(root) {
		if node.attr(attr) == value {
			return node
		}
	}
	return nil
}

func boardHTMLDescendants(root *boardHTMLNode) []*boardHTMLNode {
	var nodes []*boardHTMLNode
	var walk func(*boardHTMLNode)
	walk = func(node *boardHTMLNode) {
		nodes = append(nodes, node)
		for _, child := range node.children {
			walk(child)
		}
	}
	walk(root)
	return nodes
}

func boardHTMLAttrHas(node *boardHTMLNode, attr, value string) bool {
	if attr != "class" {
		return node.attr(attr) == value
	}
	for _, class := range strings.Fields(node.attr(attr)) {
		if class == value {
			return true
		}
	}
	return false
}

func boardHTMLWithin(node, ancestor *boardHTMLNode) bool {
	for parent := node.parent; parent != nil; parent = parent.parent {
		if parent == ancestor {
			return true
		}
	}
	return false
}

func boardHTMLNodeName(node *boardHTMLNode) string {
	if id := node.attr("id"); id != "" {
		return node.tag + "#" + id
	}
	if panel := node.attr("data-inbox-panel"); panel != "" {
		return node.tag + "[data-inbox-panel=" + panel + "]"
	}
	return node.tag
}

type boardCSSRules struct {
	props map[string]map[string]map[string]string // media -> selector -> prop -> val
}

func (r boardCSSRules) get(media, selector, prop string) string {
	return r.props[normalizeCSSMedia(media)][normalizeCSSSpace(selector)][strings.ToLower(strings.TrimSpace(prop))]
}

func (r boardCSSRules) has(media, selector string) bool {
	_, ok := r.props[normalizeCSSMedia(media)][normalizeCSSSpace(selector)]
	return ok
}

var cssCommentRe = regexp.MustCompile(`(?s)/\*.*?\*/`)

func parseBoardCSS(css string) boardCSSRules {
	rules := boardCSSRules{props: map[string]map[string]map[string]string{}}
	parseBoardCSSBlock(cssCommentRe.ReplaceAllString(css, ""), "", rules.props)
	return rules
}

func parseBoardCSSBlock(src, media string, out map[string]map[string]map[string]string) {
	mediaKey := normalizeCSSMedia(media)
	for i := 0; i < len(src); {
		for i < len(src) && (src[i] == ' ' || src[i] == '\t' || src[i] == '\n' || src[i] == '\r') {
			i++
		}
		if i >= len(src) {
			break
		}
		open := strings.IndexByte(src[i:], '{')
		if open < 0 {
			break
		}
		header := strings.TrimSpace(src[i : i+open])
		bodyStart := i + open + 1
		depth, j := 1, bodyStart
		for j < len(src) && depth > 0 {
			switch src[j] {
			case '{':
				depth++
			case '}':
				depth--
			}
			j++
		}
		body := src[bodyStart : j-1]
		i = j
		if strings.HasPrefix(header, "@media") {
			sub := strings.TrimSpace(strings.TrimPrefix(header, "@media"))
			parseBoardCSSBlock(body, sub, out)
			continue
		}
		if strings.HasPrefix(header, "@") {
			continue
		}
		if out[mediaKey] == nil {
			out[mediaKey] = map[string]map[string]string{}
		}
		decls := parseBoardCSSDecls(body)
		for _, sel := range splitCSSSelectors(header) {
			if sel == "" {
				continue
			}
			if out[mediaKey][sel] == nil {
				out[mediaKey][sel] = map[string]string{}
			}
			for k, v := range decls {
				out[mediaKey][sel][k] = v
			}
		}
	}
}

func parseBoardCSSDecls(body string) map[string]string {
	decls := map[string]string{}
	for _, part := range strings.Split(body, ";") {
		colon := strings.IndexByte(part, ':')
		if colon < 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(part[:colon]))
		v := normalizeCSSSpace(part[colon+1:])
		if k != "" {
			decls[k] = v
		}
	}
	return decls
}

func splitCSSSelectors(header string) []string {
	var out []string
	depth, start := 0, 0
	for i := 0; i < len(header); i++ {
		switch header[i] {
		case '(', '[':
			depth++
		case ')', ']':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				out = append(out, normalizeCSSSpace(header[start:i]))
				start = i + 1
			}
		}
	}
	out = append(out, normalizeCSSSpace(header[start:]))
	return out
}

func normalizeCSSSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func normalizeCSSMedia(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")") {
		s = s[1 : len(s)-1]
	}
	s = normalizeCSSSpace(s)
	return strings.ReplaceAll(s, ": ", ":")
}
