package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheck(t *testing.T) {
	tests := []struct {
		name    string
		source  string
		files   map[string]string
		wantErr string
	}{
		{
			name:   "good link",
			source: "[guide](guide.md#hello-world)",
			files:  map[string]string{"guide.md": "# Hello, World!\n"},
		},
		{
			name:    "missing file",
			source:  "[missing](missing.md)",
			wantErr: "target file does not exist",
		},
		{
			name:    "missing anchor",
			source:  "[guide](guide.md#absent)",
			files:   map[string]string{"guide.md": "# Present\n"},
			wantErr: "anchor not found",
		},
		{
			name:   "duplicate heading anchor",
			source: "[second](guide.md#repeat-1)",
			files:  map[string]string{"guide.md": "# Repeat\n# Repeat\n"},
		},
		{
			name:   "link inside code block",
			source: "```markdown\n[missing](missing.md)\n```\n",
		},
		{
			name:   "external link",
			source: "[external](https://example.invalid/missing#absent)",
		},
		{
			name:   "HTML anchor",
			source: "[saved](guide.md#saved)",
			files:  map[string]string{"guide.md": "# Guide\n\n<a id=\"saved\"></a>\n"},
		},
		{
			name:   "non-Markdown fragment",
			source: "[line](main.go#L10)",
			files:  map[string]string{"main.go": "package main\n"},
		},
		{
			name:   "footnote",
			source: "[^1]: See notes.",
		},
		{
			name:   "link inside inline code",
			source: "`[missing](missing.md)`",
		},
		{
			name:   "link in heading",
			source: "[guide](guide.md#see-guide)",
			files:  map[string]string{"guide.md": "## See [guide](x.md)\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			for name, text := range tt.files {
				if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			failures := check(root, "source.md", tt.source)
			if tt.wantErr == "" && len(failures) != 0 {
				t.Fatalf("unexpected failures: %v", failures)
			}
			if tt.wantErr != "" && (len(failures) != 1 || !strings.Contains(failures[0], tt.wantErr)) {
				t.Fatalf("failures = %v, want one containing %q", failures, tt.wantErr)
			}
		})
	}
}
