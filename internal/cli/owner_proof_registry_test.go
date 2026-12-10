package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestRunOwnerSendRequiresAMMEWithManagedPins(t *testing.T) {
	clearInstructionAgentMarkers(t)
	setOptionalEnv(t, envMe, "", false)
	t.Setenv("AMQ_NO_UPDATE_CHECK", "1")
	root := t.TempDir()
	if err := runInit([]string{"--root", root, "--agents", "lead,user"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(envRoot, root)
	t.Setenv(envBaseRoot, root)
	t.Setenv(envSession, "")
	err := Run([]string{"send", "--root", root, "--me", "user", "--to", "lead", "--body", "forged owner words", "--json"}, "test")
	pin, pinPresent := os.LookupEnv(envMe)
	if err == nil || GetExitCode(err) != ExitContextMismatch {
		t.Fatalf("Run owner send error = %v, want context mismatch; AM_ME=%q present=%v AM_BASE_ROOT=%q", err, pin, pinPresent, os.Getenv(envBaseRoot))
	}
}

func TestOwnerProofCommandRegistryIsExhaustive(t *testing.T) {
	classified := map[string]bool{}
	for _, group := range []struct {
		ownerProof bool
		paths      []string
	}{
		{ownerProof: true, paths: []string{
			"__instruction-capture",
			"cleanup",
			"instruction configure",
			"instruction promote",
			"instruction resolve",
			"instruction supersede",
			"reply",
			"send",
			"thread settle",
			"board attach",
			"board bind-claude-list",
			"board cancel",
			"board detach",
			"board dismiss",
			"board reopen",
			"board unbind-claude-list",
		}},
		{ownerProof: false, paths: []string{
			"__codex-notify",
			"__launch-exec",
			"__terminal-relay",
			"completion",
			"coop",
			"coop exec",
			"coop hook",
			"coop init",
			"coop install-hooks",
			"coop join",
			"coop leave",
			"coop named-inject",
			"coop parent-start",
			"coop uninstall-hooks",
			"dispatch",
			"dispatch assign",
			"dispatch finish",
			"dispatch land",
			"dispatch move",
			"dispatch next",
			"dlq",
			"dlq list",
			"dlq purge",
			"dlq read",
			"dlq retry",
			"doctor",
			"drain",
			"env",
			"gate",
			"gate check",
			"gate status",
			"handoff",
			"help",
			"init",
			"integration",
			"instruction",
			"instruction show",
			"launch",
			"list",
			"monitor",
			"peer",
			"peer pair",
			"presence",
			"presence list",
			"presence set",
			"read",
			"receipts",
			"receipts list",
			"receipts wait",
			"route",
			"route explain",
			"route peers",
			"session",
			"session create",
			"session list",
			"session resume",
			"setup",
			"shell-setup",
			"swarm",
			"swarm block",
			"swarm bridge",
			"swarm claim",
			"swarm complete",
			"swarm fail",
			"swarm join",
			"swarm leave",
			"swarm list",
			"swarm tasks",
			"thread",
			"thread list",
			"thread open",
			"trace",
			"upgrade",
			"wake",
			"wake check",
			"wake config",
			"wake dialog",
			"wake install-dialog-hook",
			"wake recover-owner",
			"wake repair",
			"wake restart",
			"wake retire",
			"wake uninstall-dialog-hook",
			"watch",
			"who",
			"board catalogue",
		}},
	} {
		for _, path := range group.paths {
			if _, duplicate := classified[path]; duplicate {
				t.Fatalf("duplicate owner-proof classification for %q", path)
			}
			classified[path] = group.ownerProof
		}
	}
	registered := discoverOwnerProofDispatchPaths(t, commands)
	registrySeen := map[string]bool{}
	var walk func(string, []CommandInfo)
	walk = func(parent string, commands []CommandInfo) {
		for _, command := range commands {
			path := command.Name
			if parent != "" {
				path = parent + " " + path
			}
			if registrySeen[path] {
				t.Fatalf("command %q is registered more than once", path)
			}
			registrySeen[path] = true
			registered[path] = true
			walk(path, command.Children)
		}
	}
	walk("", commands)

	// amq-board has a separate main package. Discover its runOwner dispatch
	// instead of trusting a second hand-maintained command list.
	repoRoot, err := cliTestRepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	mainSource, err := os.ReadFile(filepath.Join(repoRoot, "cmd", "amq-board", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := regexp.MustCompile(`(?m)^[ \t]*case[ \t]+("[^"]+"(?:[ \t]*,[ \t]*"[^"]+")*):[ \t]*\n[ \t]*return runOwner\(args\[0\], args\[1:\]\)`)
	for _, match := range dispatch.FindAllStringSubmatch(string(mainSource), -1) {
		for _, name := range strings.Split(match[1], ",") {
			path := "board " + strings.Trim(strings.TrimSpace(name), `"`)
			if registered[path] {
				t.Fatalf("command %q is registered more than once", path)
			}
			registered[path] = true
		}
	}
	for _, file := range []string{"snapshot.go", "answer.go", "owner_action.go", "owner_launch.go"} {
		data, err := os.ReadFile(filepath.Join(repoRoot, "cmd", "amq-board", file))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), "guardBoardOwnerWrite") {
			t.Errorf("cmd/amq-board/%s has no shared owner-proof guard", file)
		}
	}
	for path := range registered {
		if _, ok := classified[path]; !ok {
			t.Errorf("command %q has no owner-proof classification", path)
		}
	}
	for path := range classified {
		if !registered[path] {
			t.Errorf("owner-proof classification names unknown command %q", path)
		}
	}
	writers := map[string]int{}
	for _, writer := range ownerProofWriterCases(nil, nil) {
		writers[writer.path]++
		if ownerProof, ok := classified[writer.path]; !ok || !ownerProof {
			t.Errorf("writer %q is not classified ownerProof:true", writer.path)
		}
	}
	for path, ownerProof := range classified {
		if ownerProof && writers[path] == 0 {
			t.Errorf("owner-proof command %q has no writer probe", path)
		}
	}
}
