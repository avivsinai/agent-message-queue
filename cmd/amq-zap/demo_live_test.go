package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/hookfile"
	"github.com/avivsinai/agent-message-queue/internal/sessionguard"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
	"github.com/avivsinai/agent-message-queue/internal/workspace"
	"github.com/creack/pty"
)

func requireDemoLive(t *testing.T) {
	t.Helper()
	if os.Getenv("AMQ_ZAP_DEMO_LIVE") != "1" {
		t.Skip("set AMQ_ZAP_DEMO_LIVE=1 in an isolated environment to run the local process proof")
	}
}

// The public command boundary needs real pair and transfer processes. The
// transport is local and both homes are temporary, so no live host or network
// is involved.
func TestDemoRoundTripWithLocalTransport(t *testing.T) {
	runDemoWithLocalTransport(t, false)
}

// Regression: review found cleanup removed unrelated files added during the pause.
func TestDemoPreservesUnexpectedTopLevelFiles(t *testing.T) {
	runDemoWithLocalTransport(t, true)
}

func runDemoWithLocalTransport(t *testing.T, refuseUnexpected bool) {
	requireDemoLive(t)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX local transport")
	}
	root := t.TempDir()
	homeA, homeB := filepath.Join(root, "a"), filepath.Join(root, "b")
	bin := filepath.Join(root, "bin")
	for _, dir := range []string{homeA, homeB, bin} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = testenv.BuildGoProgram(context.Background(), testenv.GoBuildOptions{
		Dir:       repo,
		Env:       workspace.StableGitEnvironment(os.Environ()),
		Output:    bin + string(os.PathSeparator),
		BuildArgs: []string{"-buildvcs=false"},
		Packages:  []string{"./cmd/amq", "./cmd/amq-bridge", "./cmd/amq-zap"},
	})
	if err != nil {
		t.Fatalf("build demo commands: %v", err)
	}

	// Regression for the review finding that inherited Git pins selected an
	// existing repository. This staged file must remain exactly as it was.
	realRepo := filepath.Join(root, "existing")
	if err := os.Mkdir(realRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realRepo, "staged.txt"), []byte("keep staged\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "main", realRepo}, {"-C", realRepo, "add", "staged.txt"}} {
		command := exec.Command("git", args...)
		command.Env = workspace.StableGitEnvironment(os.Environ())
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("seed existing repository: %v\n%s", err, output)
		}
	}
	porcelain := func() string {
		command := exec.Command("git", "-C", realRepo, "status", "--porcelain")
		command.Env = workspace.StableGitEnvironment(os.Environ())
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("read existing repository: %v\n%s", err, output)
		}
		return string(output)
	}
	before := porcelain()

	hookSentinel := filepath.Join(root, "hook-fired")
	hookDir := filepath.Join(root, "poison-hooks")
	if err := os.Mkdir(hookDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hook := "#!/bin/sh\nprintf fired > " + hookfile.ShellQuote(hookSentinel) + "\n"
	if err := os.WriteFile(filepath.Join(hookDir, "pre-commit"), []byte(hook), 0o700); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf("[core]\nhooksPath = %s\n[commit]\ngpgSign = true\n[gpg]\nprogram = /bin/false\n", hookDir)
	for _, home := range []string{homeA, homeB} {
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Simulate two kernels containing only this temporary root's commands.
	// The initiating demo parent is absent from the real remote kernel, so
	// that one artificial row is excluded; transfer listeners stay visible.
	realPS, err := exec.LookPath("ps")
	if err != nil {
		t.Fatal(err)
	}
	psWrapper := "#!/bin/sh\n" + hookfile.ShellQuote(realPS) + " \"$@\" | awk -v root=" + hookfile.ShellQuote(root) + " '$8 ~ /^amq/ && (!index($0, root) || ($8 == \"amq-zap\" && $10 == \"demo\")) { next }; { print }'\n"
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(psWrapper), 0o700); err != nil {
		t.Fatal(err)
	}

	// OpenSSH joins command arguments for a remote shell. The shim handles
	// that form and the bridge's direct argv form without interpreting either
	// as a host connection.
	transport := "#!/bin/sh\nHOME=" + hookfile.ShellQuote(homeB) + "\nexport HOME\n" +
		"while [ \"$#\" -gt 0 ]; do case \"$1\" in --) shift; break;; -o) shift 2;; -*) shift;; *) break;; esac; done\n" +
		"[ \"$#\" -gt 0 ] || exit 64\nshift\n" +
		"if [ \"$#\" -eq 1 ]; then exec /bin/sh -c \"$1\"; fi\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(transport), 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	zap := filepath.Join(bin, "amq-zap")
	command := exec.CommandContext(ctx, zap, "demo", "user@local")
	command.Env = append(cleanDemoEnvironment(os.Environ()),
		"HOME="+homeA,
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"GIT_DIR="+filepath.Join(realRepo, ".git"),
		"GIT_WORK_TREE="+realRepo,
	)
	var unexpected []string
	var beforePair func() error
	if refuseUnexpected {
		beforePair = func() error {
			for _, home := range []string{homeA, homeB} {
				bases, err := filepath.Glob(filepath.Join(home, "zap-demo-*"))
				if err != nil || len(bases) != 1 {
					return fmt.Errorf("locate generated demo under %s: %v, %v", home, bases, err)
				}
				name := filepath.Join(bases[0], "unrelated")
				if err := os.WriteFile(name, []byte("preserve\n"), 0o600); err != nil {
					return err
				}
				unexpected = append(unexpected, name)
			}
			return nil
		}
	}
	output, err := answerDemoPrompt(command, beforePair)
	if ctx.Err() != nil {
		t.Fatalf("demo timed out: %v\n%s", ctx.Err(), output)
	}
	if refuseUnexpected {
		if err == nil {
			t.Fatalf("cleanup accepted unrelated top-level files:\n%s", output)
		}
		for _, name := range unexpected {
			if body, err := os.ReadFile(name); err != nil || string(body) != "preserve\n" {
				t.Fatalf("unrelated file %s was not preserved: %q, %v\n%s", name, body, err, output)
			}
		}
		if !bytes.Contains(output, []byte("unexpected remote top-level file")) || !bytes.Contains(output, []byte(`unexpected top-level file "unrelated"`)) {
			t.Fatalf("both hosts did not report the unrelated files:\n%s", output)
		}
		return
	}
	if err != nil {
		t.Fatalf("local transport demo: %v\n%s", err, output)
	}
	if !bytes.Contains(output, []byte("PASS: the project moved there and back")) {
		t.Fatalf("demo PASS missing:\n%s", output)
	}
	if after := porcelain(); after != before {
		t.Fatalf("existing repository changed: before %q, after %q\n%s", before, after, output)
	}
	if _, err := os.Stat(hookSentinel); !os.IsNotExist(err) {
		t.Fatalf("poisoned Git hook fired: %v", err)
	}
	for _, home := range []string{homeA, homeB} {
		leftovers, err := filepath.Glob(filepath.Join(home, "zap-demo-*"))
		if err != nil || len(leftovers) != 0 {
			t.Fatalf("demo cleanup under %s: %v, %v", home, leftovers, err)
		}
	}
}

func answerDemoPrompt(command *exec.Cmd, beforePair func() error) ([]byte, error) {
	terminal, err := pty.Start(command)
	if err != nil {
		return nil, err
	}
	defer func() { _ = terminal.Close() }()
	prompt := make(chan struct{}, 1)
	done := make(chan struct{})
	var output bytes.Buffer
	go func() {
		defer close(done)
		buffer := make([]byte, 4096)
		for {
			n, readErr := terminal.Read(buffer)
			if n > 0 {
				output.Write(buffer[:n])
				if bytes.Contains(output.Bytes(), []byte("Pin both hosts? [y/N]")) {
					select {
					case prompt <- struct{}{}:
					default:
					}
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	select {
	case <-prompt:
		time.Sleep(100 * time.Millisecond)
	case <-done:
		_ = command.Wait()
		return output.Bytes(), errors.New("pairing prompt did not appear")
	case <-time.After(30 * time.Second):
		_ = command.Process.Kill()
		_ = command.Wait()
		_ = terminal.Close()
		<-done
		return output.Bytes(), errors.New("pairing prompt timed out")
	}
	if beforePair != nil {
		if err := beforePair(); err != nil {
			_ = command.Process.Kill()
			_ = command.Wait()
			_ = terminal.Close()
			<-done
			return output.Bytes(), err
		}
	}
	if _, err := terminal.Write([]byte("y\n")); err != nil {
		_ = command.Process.Kill()
		_ = command.Wait()
		_ = terminal.Close()
		<-done
		return output.Bytes(), err
	}
	err = command.Wait()
	<-done
	return output.Bytes(), err
}

// Regression: review found cleanup trusted copied and symlinked remote markers.
func TestDemoRemoteCleanupRefusesUncertainOwnership(t *testing.T) {
	requireDemoLive(t)
	for _, change := range []string{"marker", "missing", "copied directory", "symlink marker", "unknown"} {
		t.Run(change, func(t *testing.T) {
			base := filepath.Join(t.TempDir(), "zap-demo-test")
			if err := os.Mkdir(base, 0o700); err != nil {
				t.Fatal(err)
			}
			d := &demoRun{id: "zap-demo-test", remoteBase: base, remoteCreated: true, ssh: []string{"/bin/sh", "-c"}}
			markerBody := d.id + "\n" + testDirectoryIdentity(t, base) + "\n"
			marker := filepath.Join(base, ".amq-zap-demo-owner")
			if err := os.WriteFile(marker, []byte(markerBody), 0o600); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{
				"marker":           "identity or ownership marker mismatch",
				"missing":          "not a regular file",
				"copied directory": "identity or ownership marker mismatch",
				"symlink marker":   "not a regular file",
				"unknown":          "unexpected remote top-level file",
			}[change]
			switch change {
			case "marker":
				if err := os.WriteFile(marker, []byte("other\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
			case "copied directory":
				if err := os.Rename(base, base+"-original"); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(base, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(marker, []byte(markerBody), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink marker":
				external := filepath.Join(t.TempDir(), "owner")
				if err := os.WriteFile(external, []byte(markerBody), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Remove(marker); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(external, marker); err != nil {
					t.Fatal(err)
				}
			}
			unknown := filepath.Join(base, "unknown")
			if err := os.WriteFile(unknown, []byte("preserve\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := d.cleanup()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("cleanup error = %v, want %q", err, want)
			}
			if body, err := os.ReadFile(unknown); err != nil || string(body) != "preserve\n" {
				t.Fatalf("unknown file was not preserved: %q, %v", body, err)
			}
		})
	}
}

func testDirectoryIdentity(t *testing.T, name string) string {
	t.Helper()
	out, err := exec.Command("stat", "-c", "%d:%i", "--", name).Output()
	if err != nil {
		out, err = exec.Command("stat", "-f", "%d:%i", "--", name).Output()
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

func cleanDemoEnvironment(environment []string) []string {
	blocked := map[string]bool{"AM_ME": true, sessionpin.EnvRoot: true, sessionpin.EnvRootID: true,
		sessionpin.EnvBaseRoot: true, sessionpin.EnvBaseRootID: true, sessionpin.EnvSession: true,
		"AMQ_GLOBAL_ROOT": true, "AMQ_REMOTE_BINDING": true}
	for _, name := range sessionguard.AgentSessionMarkers() {
		blocked[name] = true
	}
	out := make([]string, 0, len(environment))
	for _, entry := range environment {
		name, _, _ := strings.Cut(entry, "=")
		if !blocked[name] {
			out = append(out, entry)
		}
	}
	return out
}
