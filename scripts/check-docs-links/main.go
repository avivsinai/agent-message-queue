// check-docs-links validates relative links in tracked Markdown files.
package main

import (
	"bytes"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"golang.org/x/net/html"
)

var markdownParser = goldmark.New(goldmark.WithExtensions(extension.GFM)).Parser()

type link struct {
	target string
	line   int
}

type document struct {
	links   []link
	anchors map[string]bool
}

func parseDocument(source string) document {
	data := []byte(source)
	root := markdownParser.Parse(text.NewReader(data))
	doc := document{anchors: make(map[string]bool)}
	used := make(map[string]bool)
	addLink := func(destination []byte, pos int) {
		line := 1
		if pos >= 0 && pos <= len(data) {
			line += bytes.Count(data[:pos], []byte{'\n'})
		}
		doc.links = append(doc.links, link{target: string(destination), line: line})
	}
	addHTMLAnchors := func(fragment []byte) {
		tokenizer := html.NewTokenizer(bytes.NewReader(fragment))
		for {
			switch tokenizer.Next() {
			case html.ErrorToken:
				return
			case html.StartTagToken, html.SelfClosingTagToken:
				token := tokenizer.Token()
				for _, attr := range token.Attr {
					if attr.Key == "id" || token.Data == "a" && attr.Key == "name" {
						doc.anchors[attr.Val] = true
					}
				}
			}
		}
	}
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Link:
			addLink(n.Destination, n.Pos())
		case *ast.Image:
			addLink(n.Destination, n.Pos())
		case *ast.Heading:
			base := slug(renderedText(data, n))
			anchor := base
			for suffix := 1; used[anchor]; suffix++ {
				anchor = fmt.Sprintf("%s-%d", base, suffix)
			}
			used[anchor] = true
			doc.anchors[anchor] = true
		case *ast.RawHTML:
			addHTMLAnchors(n.Segments.Value(data))
			return ast.WalkSkipChildren, nil
		case *ast.HTMLBlock:
			addHTMLAnchors(n.Lines().Value(data))
		}
		return ast.WalkContinue, nil
	})
	return doc
}

// renderedText returns the text a heading contributes to the rendered document.
func renderedText(source []byte, heading *ast.Heading) string {
	var b strings.Builder
	_ = ast.Walk(heading, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := node.(type) {
		case *ast.Text:
			value := n.Value(source)
			if !n.IsRaw() {
				value = resolveReferences(value)
			}
			b.Write(value)
			if n.SoftLineBreak() || n.HardLineBreak() {
				b.WriteByte('\n')
			}
		case *ast.String:
			value := n.Value
			if !n.IsRaw() && !n.IsCode() {
				value = resolveReferences(value)
			}
			b.Write(value)
		case *ast.AutoLink:
			b.Write(resolveReferences(n.Label(source)))
		case *ast.Image, *ast.RawHTML:
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

func resolveReferences(value []byte) []byte {
	value = util.UnescapePunctuations(value)
	value = util.ResolveNumericReferences(value)
	return util.ResolveEntityNames(value)
}

func slug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case unicode.IsSpace(r):
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

func check(root, name, text string) []string {
	documents := map[string]document{name: parseDocument(text)}
	var failures []string
	for _, link := range documents[name].links {
		u, err := url.Parse(link.target)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s:%d: %s: invalid target", name, link.line, link.target))
			continue
		}
		if u.IsAbs() || u.Host != "" || strings.HasPrefix(u.Path, "/") {
			continue
		}
		targetName := name
		if u.Path != "" {
			targetName = filepath.Clean(filepath.Join(filepath.Dir(name), filepath.FromSlash(u.Path)))
			if _, err := os.Stat(filepath.Join(root, targetName)); err != nil {
				failures = append(failures, fmt.Sprintf("%s:%d: %s: target file does not exist", name, link.line, link.target))
				continue
			}
		}
		if u.Fragment == "" || !strings.HasSuffix(targetName, ".md") {
			continue
		}
		doc, ok := documents[targetName]
		if !ok {
			data, err := os.ReadFile(filepath.Join(root, targetName))
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s:%d: %s: cannot read target", name, link.line, link.target))
				continue
			}
			doc = parseDocument(string(data))
			documents[targetName] = doc
		}
		if !doc.anchors[u.Fragment] {
			failures = append(failures, fmt.Sprintf("%s:%d: %s: anchor not found", name, link.line, link.target))
		}
	}
	return failures
}

func main() {
	output, err := exec.Command("git", "ls-files", "-z", "--", "*.md").Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-docs-links: list Markdown files: %v\n", err)
		os.Exit(2)
	}
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-docs-links: working directory: %v\n", err)
		os.Exit(2)
	}
	failures := 0
	for _, name := range strings.Split(string(output), "\x00") {
		if name == "" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			fmt.Fprintf(os.Stderr, "check-docs-links: read %s: %v\n", name, err)
			os.Exit(2)
		}
		for _, failure := range check(root, name, string(data)) {
			fmt.Println(failure)
			failures++
		}
	}
	if failures > 0 {
		os.Exit(1)
	}
}
