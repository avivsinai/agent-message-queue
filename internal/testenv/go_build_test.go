package testenv

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestBuildGoProgramIncludesTransitiveAndEmbeddedInputs(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module example.com/cacheprobe\n\ngo 1.23\n",
		"main.go": `package main
import (
 "fmt"
 "example.com/cacheprobe/dep"
)
func main() { fmt.Print(dep.Message) }
`,
		"dep/dep.go": `package dep
import _ "embed"
//go:embed message.txt
var Message string
`,
		"dep/message.txt": "transitive input",
	}
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	binary := filepath.Join(dir, "cacheprobe")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := BuildGoProgram(ctx, GoBuildOptions{
		Dir: dir, Env: append(os.Environ(), "GOWORK=off"), Output: binary, Packages: []string{"."},
	}); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(binary).CombinedOutput()
	if err != nil {
		t.Fatalf("run built program: %v\n%s", err, output)
	}
	if got, want := string(output), "transitive input"; got != want {
		t.Fatalf("built program output = %q, want %q", got, want)
	}
}

func TestSourceDirectoriesTrackNewPackageAndEmbedFiles(t *testing.T) {
	// PR #3257 review: fixed checkout directory mtimes must not hide new files.
	root := filepath.Join(string(filepath.Separator), "module")
	pkg := goPackageInputs{Dir: filepath.Join(root, "dep"), EmbedFiles: []string{
		filepath.Join(root, "dep", "web", "index.html"),
		filepath.Join(root, "dep", "web", "nested", "asset.txt"),
	}}
	got := pkg.sourceDirectories()
	want := []string{
		filepath.Join(root, "dep"),
		filepath.Join(root, "dep", "web"),
		filepath.Join(root, "dep", "web", "nested"),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("sourceDirectories() = %q, want %q", got, want)
	}
}
