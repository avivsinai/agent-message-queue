package archtest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	architecturePrincipleHeading = regexp.MustCompile(`(?m)^- \*\*(?:Unix-like tools|Robust|Harness-agnostic|Portable|Simple and separated)\.\*\*`)
	architectureTestName         = regexp.MustCompile(`\bTest[A-Za-z0-9_]+\b`)
	architectureMakeTarget       = regexp.MustCompile(`\bmake ([a-z0-9][a-z0-9-]*)\b`)
	architectureTestDeclaration  = regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)
)

// TestArchitecturePrincipleChecksExist keeps the checks named by the design
// principles connected to real test functions and Makefile targets.
func TestArchitecturePrincipleChecksExist(t *testing.T) {
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "docs", "architecture.md"))
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(raw), "## Philosophy\n")
	if start < 0 {
		t.Fatal("docs/architecture.md has no Philosophy section")
	}
	section := string(raw)[start:]
	end := strings.Index(section, "\n## Layers\n")
	if end < 0 {
		t.Fatal("docs/architecture.md has no Layers section after Philosophy")
	}
	section = section[:end]

	testDeclarations := architectureTestDeclarations(t, root)
	makefile, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	principles := architecturePrincipleHeading.FindAllStringIndex(section, -1)
	if len(principles) != 5 {
		t.Fatalf("Philosophy has %d design principles, want 5", len(principles))
	}
	for i, principle := range principles {
		block := section[principle[0]:]
		if i+1 < len(principles) {
			block = section[principle[0]:principles[i+1][0]]
		}
		for _, label := range []string{"Forbids:", "Held by:"} {
			if count := strings.Count(block, label); count != 1 {
				t.Errorf("principle at byte %d has %d %s labels, want 1", principle[0], count, label)
			}
		}
		for _, name := range architectureTestName.FindAllString(block, -1) {
			if !testDeclarations[name] {
				t.Errorf("%s names %s, but no Go test declares it", architecturePrincipleName(block), name)
			}
		}
		for _, match := range architectureMakeTarget.FindAllStringSubmatch(block, -1) {
			target := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(match[1]) + `:`)
			if !target.Match(makefile) {
				t.Errorf("%s names make %s, but the Makefile has no such target", architecturePrincipleName(block), match[1])
			}
		}
	}
}

func architecturePrincipleName(block string) string {
	end := strings.Index(block, "\n")
	if end < 0 {
		return block
	}
	return block[:end]
}

func architectureTestDeclarations(t *testing.T, root string) map[string]bool {
	t.Helper()
	declarations := map[string]bool{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(entry.Name(), "_test.go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range architectureTestDeclaration.FindAllSubmatch(raw, -1) {
			declarations[string(match[1])] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("collect Go test declarations: %v", err)
	}
	return declarations
}
