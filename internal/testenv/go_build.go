package testenv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// GoBuildOptions describes a child go build without changing its environment
// or build flags. Output is a file for one package and a directory for several.
type GoBuildOptions struct {
	Dir       string
	Env       []string
	Output    string
	BuildArgs []string
	Packages  []string
}

// BuildGoProgram builds packages and stats every source file selected by the
// same build flags. Those stats let Go's test cache observe source changes
// hidden behind a child go build.
func BuildGoProgram(ctx context.Context, options GoBuildOptions) error {
	if len(options.Packages) == 0 {
		return fmt.Errorf("build Go program: no packages")
	}
	listArgs := append([]string{"list", "-deps", "-json"}, options.BuildArgs...)
	listArgs = append(listArgs, options.Packages...)
	list := exec.CommandContext(ctx, "go", listArgs...)
	list.Dir = options.Dir
	list.Env = options.Env
	var listOutput, listError bytes.Buffer
	list.Stdout = &listOutput
	list.Stderr = &listError
	if err := list.Run(); err != nil {
		return fmt.Errorf("list Go program inputs: %w\n%s", err, listError.Bytes())
	}

	buildArgs := append([]string{"build"}, options.BuildArgs...)
	buildArgs = append(buildArgs, "-o", options.Output)
	buildArgs = append(buildArgs, options.Packages...)
	build := exec.CommandContext(ctx, "go", buildArgs...)
	build.Dir = options.Dir
	build.Env = options.Env
	output, err := build.CombinedOutput()
	if err != nil {
		return fmt.Errorf("build %s: %w\n%s", strings.Join(options.Packages, " "), err, output)
	}

	decoder := json.NewDecoder(&listOutput)
	statted := make(map[string]struct{})
	readDirs := make(map[string]struct{})
	for decoder.More() {
		var pkg goPackageInputs
		if err := decoder.Decode(&pkg); err != nil {
			return fmt.Errorf("decode Go program inputs: %w", err)
		}
		for _, name := range pkg.sourceFiles() {
			path := name
			if !filepath.IsAbs(path) {
				path = filepath.Join(pkg.Dir, name)
			}
			if _, ok := statted[path]; ok {
				continue
			}
			if _, err := os.Stat(path); err != nil {
				return fmt.Errorf("stat Go program input %s: %w", path, err)
			}
			statted[path] = struct{}{}
		}
		for _, dir := range pkg.sourceDirectories() {
			if _, ok := readDirs[dir]; ok {
				continue
			}
			if _, err := os.ReadDir(dir); err != nil {
				return fmt.Errorf("read Go program input directory %s: %w", dir, err)
			}
			readDirs[dir] = struct{}{}
		}
	}
	return nil
}

type goPackageInputs struct {
	Dir             string
	GoFiles         []string
	CgoFiles        []string
	CompiledGoFiles []string
	CFiles          []string
	CXXFiles        []string
	MFiles          []string
	HFiles          []string
	FFiles          []string
	SFiles          []string
	SwigFiles       []string
	SwigCXXFiles    []string
	SysoFiles       []string
	EmbedFiles      []string
}

func (pkg goPackageInputs) sourceDirectories() []string {
	var directories []string
	if pkg.Dir != "" {
		directories = append(directories, pkg.Dir)
	}
	for _, name := range pkg.EmbedFiles {
		if !filepath.IsAbs(name) {
			name = filepath.Join(pkg.Dir, name)
		}
		if dir := filepath.Dir(name); dir != "" && dir != "." {
			directories = append(directories, dir)
		}
	}
	return directories
}

func (pkg goPackageInputs) sourceFiles() []string {
	var files []string
	for _, group := range [][]string{
		pkg.GoFiles, pkg.CgoFiles, pkg.CompiledGoFiles,
		pkg.CFiles, pkg.CXXFiles, pkg.MFiles, pkg.HFiles, pkg.FFiles,
		pkg.SFiles, pkg.SwigFiles, pkg.SwigCXXFiles, pkg.SysoFiles,
		pkg.EmbedFiles,
	} {
		files = append(files, group...)
	}
	return files
}
