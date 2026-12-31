package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestApplyWrapperComposesArgvAndShiftsOwnedSlots(t *testing.T) {
	wrapper := testWrapper(t)
	input := "bootstrap"
	sum := sha256.Sum256([]byte(input))
	plan := AgentPlan{
		Handle: "claude", Argv: []string{"/usr/local/bin/claude", "--session-id", "00000000-0000-4000-8000-000000000000", input},
		Cwd: "/work", AdapterMode: AdapterModeMint, ResumePolicy: ResumeEnabled,
		LaunchNonce:  "00000000-0000-4000-8000-000000000000",
		DynamicArgv:  []DynamicArg{{Index: 2, Kind: DynamicArgLaunchNonce}},
		InitialInput: &PlannedInitialInput{Kind: InitialInputArgument, SHA256: "sha256:" + hex.EncodeToString(sum[:]), ArgvIndex: 3},
	}

	wrapped, err := applyWrapper(plan, wrapper)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{wrapper.Executable, "--profile", "lead", "/usr/local/bin/claude", "--session-id", plan.LaunchNonce, input}
	if !slices.Equal(wrapped.Argv, want) {
		t.Fatalf("wrapped argv = %#v, want %#v", wrapped.Argv, want)
	}
	if wrapped.DynamicArgv[0].Index != 5 || wrapped.InitialInput.ArgvIndex != 6 {
		t.Fatalf("shifted slots = dynamic:%#v initial:%#v", wrapped.DynamicArgv, wrapped.InitialInput)
	}
	provider, err := providerExecutable(wrapped)
	if err != nil || provider != "/usr/local/bin/claude" {
		t.Fatalf("provider executable = %q, %v", provider, err)
	}
}

func TestWrapperProjectContainmentRejectsProjectPathAndAcceptsOutside(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(project, "wrapper")
	if err := os.WriteFile(inside, []byte("wrapper"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := validateWrapperFileForProject(&Wrapper{Executable: inside}, project)
	var pathErr *LaunchPathError
	if !errors.As(err, &pathErr) || pathErr.Code != WrapperProjectContainedCode {
		t.Fatalf("project wrapper error = %v, want %s", err, WrapperProjectContainedCode)
	}
	projectLink := filepath.Join(root, "project-link")
	if err := os.Symlink(inside, projectLink); err != nil {
		t.Fatal(err)
	}
	err = validateWrapperFileForProject(&Wrapper{Executable: projectLink}, project)
	if !errors.As(err, &pathErr) || pathErr.Code != WrapperProjectContainedCode {
		t.Fatalf("symlinked project wrapper error = %v, want %s", err, WrapperProjectContainedCode)
	}

	outside := filepath.Join(root, "wrapper")
	if err := os.WriteFile(outside, []byte("wrapper"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := validateWrapperFileForProject(&Wrapper{Executable: outside}, project); err != nil {
		t.Fatalf("outside wrapper rejected: %v", err)
	}
}

// Review finding: maintainer request. Refused wrapper files have short reasons.
func TestWrapperRefusalsUseShortText(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte("wrapper"), mode); err != nil {
			t.Fatal(err)
		}
	}
	missing := filepath.Join(root, "missing-wrapper")
	folder := filepath.Join(root, "wrapper-folder")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	notExecutable := filepath.Join(root, "not-executable")
	write(notExecutable, 0o600)
	noReadDir := filepath.Join(root, "no-read")
	if err := os.Mkdir(noReadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	noRead := filepath.Join(noReadDir, "wrapper")
	write(noRead, 0o700)
	if err := os.Chmod(noReadDir, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(noReadDir, 0o700) })
	contained := filepath.Join(project, "provider")
	write(contained, 0o700)
	containedWrapper := filepath.Join(project, "wrapper")
	write(containedWrapper, 0o700)

	tests := []struct {
		name        string
		path        string
		containment bool
		want        string
		wantIs      error
		wantCode    string
	}{
		{name: "missing", path: missing, want: "wrapper executable: not found", wantIs: fs.ErrNotExist},
		{name: "no read permission", path: noRead, want: "wrapper executable: no permission to read", wantIs: fs.ErrPermission},
		{name: "folder", path: folder, want: "wrapper executable: not a regular file"},
		{name: "not executable", path: notExecutable, want: "wrapper executable: not executable by this user"},
		{name: "provider containment", path: contained, containment: true, want: "provider_project_contained: provider executable resolves inside the project", wantCode: ProviderProjectContainedCode},
		{name: "wrapper containment", path: containedWrapper, want: "wrapper_project_contained: wrapper executable resolves inside the project", wantCode: WrapperProjectContainedCode},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.name == "no read permission" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("file permission check is not reliable for this user or platform")
			}
			var err error
			if test.containment {
				err = ValidateExecutableContainment(test.path, project, ClaudeProvider)
			} else {
				err = validateWrapperFileForProject(&Wrapper{Executable: test.path}, project)
			}
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %q", err, test.want)
			}
			if strings.Contains(err.Error(), test.path) {
				t.Fatalf("error contains the declared path: %q", err)
			}
			if test.wantIs != nil && !errors.Is(err, test.wantIs) {
				t.Fatalf("errors.Is(%v, %v) = false", err, test.wantIs)
			}
			if test.wantCode != "" {
				var pathErr *LaunchPathError
				if !errors.As(err, &pathErr) || pathErr.Code != test.wantCode {
					t.Fatalf("containment error = %v, want %s", err, test.wantCode)
				}
			}
		})
	}
}

func TestWrapperChangesPlanAndTrustDigests(t *testing.T) {
	wrapper := testWrapper(t)
	base := validPlan()
	wrapped := validPlan()
	var err error
	wrapped.Agents[0], err = applyWrapper(wrapped.Agents[0], wrapper)
	if err != nil {
		t.Fatal(err)
	}
	basePlan, _ := base.SemanticDigest()
	baseTrust, _ := base.TrustSemanticDigest()
	wrappedPlan, err := wrapped.SemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	wrappedTrust, err := wrapped.TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if basePlan == wrappedPlan || baseTrust == wrappedTrust {
		t.Fatalf("wrapper did not change both digests: plan=%t trust=%t", basePlan != wrappedPlan, baseTrust != wrappedTrust)
	}
	changed := wrapped
	changed.Agents = slices.Clone(wrapped.Agents)
	changed.Agents[0].Wrapper = cloneWrapper(wrapped.Agents[0].Wrapper)
	changed.Agents[0].Argv = slices.Clone(wrapped.Agents[0].Argv)
	changed.Agents[0].Wrapper.Args[1] = "reviewer"
	changed.Agents[0].Argv[2] = "reviewer"
	changedTrust, err := changed.TrustSemanticDigest()
	if err != nil {
		t.Fatal(err)
	}
	if changedTrust == wrappedTrust {
		t.Fatal("wrapper args did not change trust digest")
	}
}

func testWrapper(t *testing.T) *Wrapper {
	t.Helper()
	path := filepath.Join(t.TempDir(), "seat-wrapper")
	if err := os.WriteFile(path, []byte("wrapper"), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Wrapper{Executable: path, Args: []string{"--profile", "lead"}}
}
