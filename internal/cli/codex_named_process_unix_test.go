//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// An untouched composer is a valid session state, not a naming failure.
// Exercise the real wait loop through idle probes and a verified process exit.
func TestCodexNamingWaitsForIdleComposerAndStopsWhenProcessEnds(t *testing.T) {
	oldLocate, oldPoll, oldStart := locateCodexProcessThreadForWait, codexNamedDiscoveryPoll, startCodexNamingSidecar
	t.Cleanup(func() {
		locateCodexProcessThreadForWait, codexNamedDiscoveryPoll, startCodexNamingSidecar = oldLocate, oldPoll, oldStart
	})
	codexNamedDiscoveryPoll = time.Millisecond
	calls := 0
	locateCodexProcessThreadForWait = func(ctx context.Context, _ codexNamingTarget) (codexProcessThread, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > codexNamedProbeTimeout {
			t.Fatal("discovery probe has no bounded deadline")
		}
		calls++
		if calls < 4 {
			return codexProcessThread{}, errCodexThreadNotReady
		}
		return codexProcessThread{}, errCodexNamingTargetEnded
	}
	startCodexNamingSidecar = func(string) (*codexSidecar, error) {
		t.Fatal("idle composer caused a naming mutation")
		return nil, errors.New("unexpected")
	}
	if err := runCodexNamedSidecar("session1/codex", codexNamingTarget{}); err != nil {
		t.Fatalf("normal idle-then-exit produced a warning: %v", err)
	}
	if calls != 4 {
		t.Fatalf("discovery calls = %d, want 4", calls)
	}
}

func TestValidateCodexNamingTargetRejectsReplacedProcess(t *testing.T) {
	oldInspect := inspectCodexNamingProcess
	t.Cleanup(func() { inspectCodexNamingProcess = oldInspect })
	inspectCodexNamingProcess = func(int) wakeProcessInfo {
		return wakeProcessInfo{Running: true, StartToken: "replacement", BootID: "boot"}
	}
	_, err := validateCodexNamingTarget(codexNamingTarget{PID: 42, ProcessStart: "original", BootID: "boot"})
	if err == nil || !strings.Contains(err.Error(), "identity changed") {
		t.Fatalf("validateCodexNamingTarget error = %v, want replacement refusal", err)
	}
}

// Current Node can replace codex.js with its native binary in the same process.
func TestValidateCodexNamingTargetNPMExecve(t *testing.T) {
	oldInspect := inspectCodexNamingProcess
	t.Cleanup(func() { inspectCodexNamingProcess = oldInspect })
	triple, platformPackage := codexNPMPlatformForTest(t)

	for _, tc := range []struct {
		name                  string
		platformPackage       bool
		platformBinaryMissing bool
		nestedPlatform        bool
		runAncestorCopy       bool
		symlinkProvider       bool
		outsidePackage        bool
		changedProcessStart   bool
		wantReady             bool
		wantError             string
	}{
		{name: "main package vendor fallback", wantReady: true},
		{name: "resolved platform package through launcher symlink", platformPackage: true, symlinkProvider: true, wantReady: true},
		{name: "native binary outside package", outsidePackage: true, wantError: "not the pinned Codex binary"},
		{name: "changed process start", changedProcessStart: true, wantError: "process identity changed"},
		{name: "resolved platform package without binary", platformPackage: true, platformBinaryMissing: true, wantError: "not the pinned Codex binary"},
		{name: "nested platform package wins over ancestor copy", platformPackage: true, nestedPlatform: true, wantReady: true},
		{name: "ancestor platform copy shadowed by nested package", platformPackage: true, nestedPlatform: true, runAncestorCopy: true, wantError: "not the pinned Codex binary"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			writeFile := func(path, contents string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			packageRoot := filepath.Join(root, "node_modules", "@openai", "codex")
			launcher := filepath.Join(packageRoot, "bin", "codex.js")
			writeFile(filepath.Join(packageRoot, "package.json"), `{"name":"@openai/codex","bin":{"codex":"bin/codex.js"}}`)
			writeFile(launcher, "// Codex npm launcher\n")
			mainNative := filepath.Join(packageRoot, "vendor", triple, "bin", "codex")
			writeFile(mainNative, "native Codex\n")

			native := mainNative
			if tc.platformPackage {
				platformRoot := filepath.Join(root, "node_modules", "@openai", strings.TrimPrefix(platformPackage, "@openai/"))
				// The platform package is published under an npm alias, so its
				// manifest name is the main package name.
				writeFile(filepath.Join(platformRoot, "package.json"), `{"name":"@openai/codex"}`)
				if !tc.platformBinaryMissing {
					native = filepath.Join(platformRoot, "vendor", triple, "bin", "codex")
					writeFile(native, "platform Codex\n")
				}
				if tc.nestedPlatform {
					// A global npm install nests the platform package under the main
					// package; Node's lookup finds that copy before an ancestor copy.
					nestedRoot := filepath.Join(packageRoot, "node_modules", "@openai", strings.TrimPrefix(platformPackage, "@openai/"))
					writeFile(filepath.Join(nestedRoot, "package.json"), `{"name":"@openai/codex"}`)
					nested := filepath.Join(nestedRoot, "vendor", triple, "bin", "codex")
					writeFile(nested, "nested platform Codex\n")
					if !tc.runAncestorCopy {
						native = nested
					}
				}
			}
			if tc.outsidePackage {
				native = filepath.Join(root, "outside", "codex")
				writeFile(native, "unrelated native binary\n")
			}

			provider := launcher
			if tc.symlinkProvider {
				provider = filepath.Join(root, "bin", "codex")
				if err := os.MkdirAll(filepath.Dir(provider), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(launcher, provider); err != nil {
					t.Fatal(err)
				}
			}
			initial := filepath.Join(root, "node")
			writeFile(initial, "initial Node executable\n")
			providerID, err := fileIdentity(provider)
			if err != nil {
				t.Fatal(err)
			}
			initialID, err := fileIdentity(initial)
			if err != nil {
				t.Fatal(err)
			}
			target := codexNamingTarget{
				PID: 42, ProcessStart: "original", BootID: "boot",
				InitialExecutable: initial, InitialIdentity: initialID,
				ProviderBinary: provider, ProviderIdentity: providerID,
			}
			start := target.ProcessStart
			if tc.changedProcessStart {
				start = "replacement"
			}
			inspectCodexNamingProcess = func(pid int) wakeProcessInfo {
				if pid != target.PID {
					t.Fatalf("inspected PID = %d, want %d", pid, target.PID)
				}
				return wakeProcessInfo{Running: true, StartToken: start, BootID: target.BootID, ExecutablePath: native}
			}

			ready, err := validateCodexNamingTarget(target)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("validateCodexNamingTarget error = %v, want %q", err, tc.wantError)
				}
				if ready {
					t.Fatal("refused target is ready")
				}
				return
			}
			if err != nil {
				t.Fatalf("validateCodexNamingTarget: %v", err)
			}
			if !ready {
				t.Fatal("npm execve target is not ready")
			}
		})
	}
}

func codexNPMPlatformForTest(t *testing.T) (string, string) {
	t.Helper()
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "darwin/amd64":
		return "x86_64-apple-darwin", "@openai/codex-darwin-x64"
	case "darwin/arm64":
		return "aarch64-apple-darwin", "@openai/codex-darwin-arm64"
	case "linux/amd64":
		return "x86_64-unknown-linux-musl", "@openai/codex-linux-x64"
	case "linux/arm64":
		return "aarch64-unknown-linux-musl", "@openai/codex-linux-arm64"
	default:
		t.Skipf("Codex npm has no %s/%s target", runtime.GOOS, runtime.GOARCH)
		return "", ""
	}
}
