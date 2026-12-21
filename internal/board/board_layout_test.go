package board

import (
	"encoding/xml"
	"io"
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
