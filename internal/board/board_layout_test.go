package board

import (
	"encoding/xml"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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
		if got, want := len(app.children), 2; got != want {
			t.Errorf("#app has %d direct children, want %d", got, want)
		}
		for i, want := range []struct{ tag, attr, value string }{
			{"aside", "class", "sidebar"},
			{"main", "id", "content"},
		} {
			if i >= len(app.children) {
				break
			}
			child := app.children[i]
			if child.tag != want.tag || !boardHTMLAttrHas(child, want.attr, want.value) {
				t.Errorf("#app child %d = %s %v, want %s with %s=%q", i, child.tag, child.attrs, want.tag, want.attr, want.value)
			}
		}
		if nav := boardHTMLElement(root, "id", "sidebar"); nav == nil || nav.tag != "nav" || len(app.children) == 0 || !boardHTMLWithin(nav, app.children[0]) {
			t.Error("the sidebar navigation is not inside the sidebar column")
		}
		column := boardHTMLElement(root, "id", "page")
		if column == nil || !boardHTMLAttrHas(column, "class", "page") || !boardHTMLWithin(column, content) {
			t.Fatal("main#content lacks its .page column")
		}
		for _, node := range boardHTMLDescendants(root) {
			if node.tag == "section" && (boardHTMLAttrHas(node, "class", "view") || node.attr("data-inbox-panel") != "") && !boardHTMLWithin(node, column) {
				t.Errorf("%s is outside main#content > .page", boardHTMLNodeName(node))
			}
		}
	})

	// The shared CSS keeps its source spacing; compare rules without whitespace.
	flat := func(css string) string { return strings.Join(strings.Fields(css), "") }
	sharedCSS := flat(pageCSS)

	t.Run("reference theme cosmetics", func(t *testing.T) {
		// The board uses the warm light reference theme, not a teal left-aligned one.
		for _, want := range []string{
			"--ground: #FAF9F5", "--sidebar: #F3F1EA", "--active: #E6E2D6",
			"--card: #FFFFFF", "--line: #E5E1D6", "--row-line: #EAE6DB",
			"--ink: #1F1E1D", "--body: #4A4843", "--muted: #66645E",
			"--disabled: #9C998F", "--placeholder: #6B6962", "--accent: #C6613F",
			"--field: #908B7F", "--wait-ink: #8A3A1C", "--accent-text: var(--wait-ink)",
			// A link is ink, not rust; its fine underline turns ink under the pointer.
			"a, .linkish { color: var(--ink); text-decoration: underline; text-decoration-color: var(--field);",
			"a:hover, .linkish:not(:disabled):hover { text-decoration-color: currentColor; }",
			"--ui: Inter, system-ui, sans-serif", "--serif: Newsreader, Georgia, serif",
			"body { margin: 0; background: var(--ground); color: var(--ink); font: 15px/1.5 Inter, system-ui, sans-serif; font-variant-numeric: tabular-nums; }",
			"h1 { margin: 0; font: 500 32px Newsreader, Georgia, serif;",
			".shell { display: flex; flex-wrap: wrap; min-height: 100vh; }",
			".sidebar { flex: 1 1 260px; max-width: 260px; display: flex; position: sticky; top: 0; height: 100vh;",
			".nav-item.current { background: var(--active); font-weight: 600; }",
			"main { flex: 999 1 560px; min-width: 0; padding: 40px clamp(16px, 4vw, 48px); }",
			// One frame for every page, so each title starts at the same
			// place: a reading page keeps a 900px lane at its left edge.
			".page { max-width: 1180px; margin: 0 auto; }",
			".page > * { max-width: 900px; }",
			".page > .view-team { max-width: none; }",
			".question-title { margin: 6px 0 8px; font: 500 24px/1.25 Newsreader, Georgia, serif; }",
			".btn.primary { border-color: var(--ink); background: var(--ink); color: var(--ground); }",
			".chip.on, .chip[aria-pressed=\"true\"] { background: var(--ink); border-color: var(--ink); color: var(--ground); }",
			"input::placeholder, textarea::placeholder { color: var(--placeholder); }",
		} {
			if !strings.Contains(sharedCSS, flat(want)) {
				t.Errorf("shared CSS lacks reference theme rule %q", want)
			}
		}
		for _, pair := range []struct{ name, text, ground string }{
			{"rust text on the sidebar", "#8A3A1C", "#F3F1EA"},
			{"muted text on the sidebar", "#66645E", "#F3F1EA"},
			{"placeholder text on a field", "#6B6962", "#FFFFFF"},
		} {
			if got := boardTestContrast(t, pair.text, pair.ground); got < 4.5 {
				t.Errorf("%s contrast = %.2f:1, want at least 4.5:1", pair.name, got)
			}
		}
		// A field's border is a control edge: 3:1 on its own fill.
		if got := boardTestContrast(t, "#908B7F", "#FFFFFF"); got < 3 {
			t.Errorf("field border contrast = %.2f:1, want at least 3:1", got)
		}
	})

	t.Run("script focus keeps the heading plain", func(t *testing.T) {
		// After a page load or a mouse click the script-focused view heading shows
		// no 3px accent focus ring around the page title.
		if !strings.Contains(sharedCSS, flat(".view h1[data-programmatic-focus]:focus-visible { outline: none; }")) || !strings.Contains(pageJS, `heading.setAttribute("data-programmatic-focus", "")`) {
			t.Error("a script-focused view heading shows the keyboard focus ring")
		}
	})

	t.Run("narrow widths fold the reference sidebar", func(t *testing.T) {
		// At 860px and below the sidebar is a static block on top: one 56px
		// bar with the board's name, the live state and a Menu button. Once
		// the script runs, its links and footer fold under that button, so
		// the page starts below the bar. It is not a slide-in drawer behind a scrim.
		narrow := cssMediaBlocks(sharedCSS, "(max-width:860px)")
		for _, want := range []string{
			".sidebar { flex: 1 1 100%; max-width: 100%; position: static; height: auto; overflow-y: visible; }",
			".sidebar-nav { min-height: 0; padding: 0 6px; border-right: 0; border-bottom: 1px solid var(--line); }",
			".brand { min-height: 56px; padding: 0 10px; }",
			".brand-name { overflow: hidden; overflow-wrap: normal; text-overflow: ellipsis; white-space: nowrap; }",
			".bar-live { display: inline-flex;",
			// A closed menu hides the links and the footer, but never a failed update.
			`.enhanced .sidebar-nav:has(.menu-toggle[aria-expanded="false"]) :is(.menu-items, .sidebar-footer:not(:has(.live-fail:not([hidden]))), .sidebar-footer > :not(.live-fail)) { display: none; }`,
		} {
			if !strings.Contains(narrow, flat(want)) {
				t.Errorf("860px media rules lack %q", want)
			}
		}
		// Without the script the button stays hidden and the links stay open.
		if !strings.Contains(sharedCSS, flat(".bar-live, .menu-toggle { display: none; }")) || !strings.Contains(narrow, flat(".enhanced .menu-toggle { display: inline-flex;")) {
			t.Error("the Menu button shows without the script, or not on a narrow screen with it")
		}
		if strings.Contains(narrow, flat(".nav-items { grid-template-columns:")) {
			t.Error("the folded menu is not one column: the teams stand under Teams")
		}
		// The drawer must not come back at any width, in the CSS or the page.
		rules := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(pageCSS, "")
		if m := regexp.MustCompile(`\.(?:menu-btn|top-brand|topbar|scrim)\b`).FindString(rules); m != "" {
			t.Errorf("shared CSS still styles drawer control %q", m)
		}
		for _, banned := range []string{".nav-open", "translateX(-100%)", "position:fixed;inset:0 auto 0 0"} {
			if strings.Contains(sharedCSS, banned) {
				t.Errorf("shared CSS still has drawer rule %q", banned)
			}
		}
		var out strings.Builder
		if err := WriteLiveHTML(&out, boardLayoutModel(t)); err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{`id="menu-btn"`, `class="scrim"`, `class="topbar"`, `data-menu-toggle`, `data-menu-close`} {
			if strings.Contains(out.String(), banned) {
				t.Errorf("page still renders drawer control %q", banned)
			}
		}
		// The button names the part it folds. The failed-update alert in the
		// footer stays outside that part, so a closed menu never hides it.
		root, err := parseBoardHTML(out.String())
		if err != nil {
			t.Fatalf("parse rendered page: %v", err)
		}
		nav, fold := boardHTMLElement(root, "id", "sidebar"), boardHTMLElement(root, "id", "menu-items")
		toggle := boardHTMLElement(root, "aria-controls", "menu-items")
		bar := boardHTMLElement(root, "class", "brand")
		title := boardHTMLElement(root, "class", "brand-name")
		if word := boardHTMLElement(root, "id", "bar-live"); bar == nil || title == nil || word == nil || toggle == nil || !boardHTMLWithin(title, bar) || !boardHTMLWithin(word, bar) || !boardHTMLWithin(toggle, bar) || boardHTMLElement(root, "class", "brand-project") != nil {
			t.Error("the bar lacks the board's name, the live state or the Menu button")
		}
		if nav == nil || fold == nil || toggle == nil || toggle.tag != "button" || toggle.attr("aria-expanded") != "false" || !boardHTMLWithin(toggle, nav) || boardHTMLWithin(toggle, fold) {
			t.Fatal("the menu lacks a Menu button outside the folded links that names them")
		}
		if links := boardHTMLElement(root, "class", "nav-items"); links == nil || !boardHTMLWithin(links, fold) {
			t.Error("the page links are not in the folded part")
		}
		if alert := boardHTMLElement(root, "id", "live-fail"); alert == nil || !boardHTMLWithin(alert, nav) || boardHTMLWithin(alert, fold) {
			t.Error("the failed-update alert folds away with the links")
		}
		// On a wide screen the Menu button has no box: Escape leaves the
		// links open and does not move focus to the hidden button. On a
		// narrow screen (the button has a box) Menu opens the links, Escape
		// folds them and gives focus back to Menu, and a link tap folds them
		// too.
		runServedPage(t, out.String(), `
  const toggle = document.querySelector(".menu-toggle");
  const escape = () => (document.listeners.keydown || []).forEach(fn => fn.call(document, {type: "keydown", key: "Escape", target: document.activeElement, preventDefault(){}}));
  // Every other row stubs the narrow-screen box, so this one checks
  // that Escape leaves the wide-screen links alone.
  fire("click", toggle);
  escape();
  assert.strictEqual(toggle.getAttribute("aria-expanded"), "true", "Escape folded the links on a wide screen");
  assert.notStrictEqual(document.activeElement, toggle, "Escape moved focus to the hidden Menu button");
  fire("click", toggle);
  toggle.getClientRects = () => [{}];
  fire("click", toggle);
  assert.strictEqual(toggle.getAttribute("aria-expanded"), "true", "Menu did not open the links");
  escape();
  assert.strictEqual(toggle.getAttribute("aria-expanded"), "false", "Escape did not fold the links");
  assert.strictEqual(document.activeElement, toggle, "Escape did not give focus back to Menu");
  fire("click", toggle);
  const link = document.getElementById("menu-items").querySelectorAll("[data-view-link]")[0];
  assert.ok(link, "the folded part has no page link");
  fire("click", link);
  assert.strictEqual(toggle.getAttribute("aria-expanded"), "false", "a link tap left the links open");
`)
	})

	// Regression for bead agent-message-queue-kufz: check the single-column
	// Teams detail panel rule, shared board classes on template and JavaScript
	// buttons, and primary button placement.
	t.Run("teams detail panel stacks and buttons use shared classes", func(t *testing.T) {
		styledClasses := map[string]bool{
			"btn": true, "chip": true, "linkish": true,
			"option": true,
			// The reference Team chart buttons carry their own full styles.
			"waits-pill": true, "lead-card": true, "org-node": true, "close-btn": true,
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

		// Source check for the single-column stacking rules at 860 px and below:
		// the Teams details panel goes under the chart, and a team's card goes
		// above its conversation (does not resolve the full CSS cascade).
		for _, rule := range []struct{ css, name, want string }{
			{assetText(t, "team_org.css"), "web/team_org.css", "@media (max-width: 860px) {\n  .org-body.with-detail { grid-template-columns: minmax(0, 1fr); }"},
			{assetText(t, "team.css"), "web/team.css", "@media (max-width: 860px) {\n  .team-body { grid-template-columns: minmax(0, 1fr); grid-template-areas: \"card\" \"chat\";"},
		} {
			if !strings.Contains(rule.css, rule.want) {
				t.Errorf("%s does not stack into one column at 860 px: missing %q", rule.name, rule.want)
			}
		}

		// Primary action placement in templates: Submit on an audit review
		// carries primary; Deny this tool call stays a plain .btn.
		for _, tc := range []struct {
			file        string
			buttonAttr  string
			wantPrimary bool
		}{
			{filepath.Join("web", "views", "inbox.html"), "data-audit-submit", true},
			{filepath.Join("web", "views", "inbox.html"), `data-gate-action="gate.deny"`, false},
		} {
			raw, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, match := range buttonRe.FindAllStringSubmatch(string(raw), -1) {
				if !strings.Contains(match[1], tc.buttonAttr) {
					continue
				}
				found = true
				cm := classRe.FindStringSubmatch(match[1])
				hasPrimary := len(cm) == 2 && strings.Contains(" "+tplExprRe.ReplaceAllString(cm[1], " ")+" ", " primary ")
				if hasPrimary != tc.wantPrimary {
					t.Errorf("%s button %s primary=%t, want %t: %s", tc.file, tc.buttonAttr, hasPrimary, tc.wantPrimary, match[0])
				}
			}
			if !found {
				t.Errorf("%s did not contain button with %s", tc.file, tc.buttonAttr)
			}
		}
	})
}

// cssMediaBlocks returns the bodies of every @media block whose query is exactly query.
func cssMediaBlocks(css, query string) string {
	return cssAtRuleBlocks(css, "media", query)
}

func cssAtRuleBlocks(css, rule, query string) string {
	var out strings.Builder
	head := "@" + rule + query + "{"
	for rest := css; ; {
		i := strings.Index(rest, head)
		if i < 0 {
			return out.String()
		}
		rest = rest[i+len(head):]
		depth := 1
		end := 0
		for end < len(rest) && depth > 0 {
			switch rest[end] {
			case '{':
				depth++
			case '}':
				depth--
			}
			end++
		}
		out.WriteString(rest[:end])
		rest = rest[end:]
	}
}

func boardTestContrast(t *testing.T, foreground, background string) float64 {
	t.Helper()
	luminance := func(color string) float64 {
		t.Helper()
		rgb, err := strconv.ParseUint(strings.TrimPrefix(color, "#"), 16, 32)
		if err != nil || len(color) != 7 {
			t.Fatalf("invalid six-digit color %q", color)
		}
		channels := []float64{float64(rgb >> 16), float64((rgb >> 8) & 0xff), float64(rgb & 0xff)}
		for i, channel := range channels {
			channel /= 255
			if channel <= 0.04045 {
				channels[i] = channel / 12.92
			} else {
				channels[i] = math.Pow((channel+0.055)/1.055, 2.4)
			}
		}
		return 0.2126*channels[0] + 0.7152*channels[1] + 0.0722*channels[2]
	}
	lighter, darker := luminance(foreground), luminance(background)
	if lighter < darker {
		lighter, darker = darker, lighter
	}
	return (lighter + 0.05) / (darker + 0.05)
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
