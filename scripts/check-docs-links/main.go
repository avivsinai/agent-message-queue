// check-docs-links validates relative links in tracked Markdown files.
package main

import (
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var (
	linkPattern       = regexp.MustCompile(`!?\[[^]]*\]\(\s*(?:<([^>]+)>|([^\s)]+))(?:\s+[^)]*)?\)`)
	referencePattern  = regexp.MustCompile(`^\s{0,3}\[[^]^][^]]*\]:\s*(?:<([^>]+)>|(\S+))`)
	headingPattern    = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+(.+?)[ \t]*#*[ \t]*$`)
	htmlAnchorPattern = regexp.MustCompile(`<a\s[^>]*\b(?:id|name)="([^"]+)"`)
	inlineCode        = regexp.MustCompile("`[^`]*`")
	headingLink       = regexp.MustCompile(`!?\[([^]]*)\]\([^)]*\)`)
)

type link struct {
	target string
	line   int
}

// markdownLines yields lines outside fenced code blocks.
func markdownLines(text string, visit func(string, int)) {
	fenced, fenceChar, fenceLen := false, byte(0), 0
	for i, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && (trimmed[0] == '`' || trimmed[0] == '~') {
			n := 0
			for n < len(trimmed) && trimmed[n] == trimmed[0] {
				n++
			}
			if n >= 3 {
				switch {
				case !fenced && !strings.HasSuffix(trimmed[n:], strings.Repeat(string(trimmed[0]), n)):
					fenced, fenceChar, fenceLen = true, trimmed[0], n
				case trimmed[0] == fenceChar && n >= fenceLen:
					fenced = false
				}
				continue
			}
		}
		if !fenced {
			visit(line, i+1)
		}
	}
}

func markdownLinks(text string) []link {
	var links []link
	markdownLines(text, func(line string, number int) {
		line = inlineCode.ReplaceAllString(line, "")
		for _, pattern := range []*regexp.Regexp{linkPattern, referencePattern} {
			for _, match := range pattern.FindAllStringSubmatch(line, -1) {
				target := match[1]
				if target == "" {
					target = match[2]
				}
				links = append(links, link{target: target, line: number})
			}
		}
	})
	return links
}

func slug(heading string) string {
	heading = headingLink.ReplaceAllString(heading, "$1")
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case r == ' ' || r == '\t':
			b.WriteByte('-')
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			b.WriteRune(r)
		}
	}
	return b.String()
}

func headings(text string) map[string]bool {
	counts := make(map[string]int)
	result := make(map[string]bool)
	markdownLines(text, func(line string, _ int) {
		for _, match := range htmlAnchorPattern.FindAllStringSubmatch(line, -1) {
			result[match[1]] = true
		}
		match := headingPattern.FindStringSubmatch(line)
		if match == nil {
			return
		}
		base := slug(match[1])
		result[base] = true
		counts[base]++
		if counts[base] > 1 {
			result[fmt.Sprintf("%s-%d", base, counts[base]-1)] = true
		}
	})
	return result
}

func check(root, name, text string) []string {
	var failures []string
	for _, link := range markdownLinks(text) {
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
		targetText := text
		if targetName != name {
			data, err := os.ReadFile(filepath.Join(root, targetName))
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s:%d: %s: cannot read target", name, link.line, link.target))
				continue
			}
			targetText = string(data)
		}
		if !headings(targetText)[u.Fragment] {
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
