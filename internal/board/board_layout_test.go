package board

import (
	"encoding/xml"
	"io"
	"regexp"
	"strings"
	"testing"
)

// Misnested inbox wrappers and an always-visible scrim displaced the board's views.
func TestBoardPageLayout(t *testing.T) {
	t.Run("views stay inside the shell", func(t *testing.T) {
		var out strings.Builder
		if err := WriteLiveHTML(&out, Model{}); err != nil {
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

	t.Run("scrim display follows the menu", func(t *testing.T) {
		rules := parseBoardCSSRules(basePageCSS)
		for _, test := range []struct {
			name, selector, media, display string
		}{
			{name: "desktop closed", selector: ".scrim", display: "none"},
			{name: "narrow open", selector: ".app.nav-open .scrim", media: "@media (max-width:860px)", display: "block"},
		} {
			t.Run(test.name, func(t *testing.T) {
				declarations, ok := rules[test.media+"\x00"+test.selector]
				if !ok {
					t.Fatalf("CSS rule %q in %q is missing", test.selector, test.media)
				}
				if got := declarations["display"]; got != test.display {
					t.Errorf("display = %q, want %q", got, test.display)
				}
			})
		}
	})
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

// parseBoardCSSRules keeps the at-rule context for each selector and declaration.
func parseBoardCSSRules(source string) map[string]map[string]string {
	rules := map[string]map[string]string{}
	var parse func(string, string)
	parse = func(block, atRule string) {
		for {
			block = strings.TrimSpace(block)
			if block == "" {
				return
			}
			open := strings.IndexByte(block, '{')
			if open < 0 {
				return
			}
			selector := strings.TrimSpace(block[:open])
			depth, end := 1, open+1
			for ; end < len(block) && depth > 0; end++ {
				switch block[end] {
				case '{':
					depth++
				case '}':
					depth--
				}
			}
			if depth != 0 {
				return
			}
			body := block[open+1 : end-1]
			if strings.HasPrefix(selector, "@media") {
				parse(body, selector)
			} else if !strings.HasPrefix(selector, "@") {
				declarations := map[string]string{}
				for _, declaration := range strings.Split(body, ";") {
					name, value, ok := strings.Cut(declaration, ":")
					if ok {
						declarations[strings.TrimSpace(name)] = strings.TrimSpace(value)
					}
				}
				rules[atRule+"\x00"+selector] = declarations
			}
			block = block[end:]
		}
	}
	parse(source, "")
	return rules
}
