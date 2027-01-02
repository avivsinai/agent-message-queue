package cli

import (
	"os"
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
			"cleanup",
			"instruction accept",
			"instruction backfill",
			"instruction configure",
			"instruction import",
			"instruction promote",
			"instruction resolve",
			"instruction start-numbering",
			"instruction supersede",
			"owner answer",
			"owner follow",
			"owner unfollow",
			"permissions decide",
			"permissions forget",
			"permissions reset",
			"reply",
			"send",
			"session remove",
			"session restore",
			"team close",
			"team declare",
			"team defaults",
			"team new",
			"team open",
			"thread settle",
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
			"dispatch park",
			"dispatch plan",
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
			"instruction",
			"instruction answer",
			"instruction list",
			"instruction promise",
			"instruction show",
			"launch",
			"launch close",
			"launch resume",
			"launch seat",
			"launch seat help",
			"launch seat add",
			"launch seat remove",
			"launch seat replace",
			"list",
			"monitor",
			"owner",
			"owner list",
			"owner watch",
			"permissions",
			"permissions list",
			"permissions show",
			"permissions status",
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
			"team",
			"team list",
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
			"who",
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
	for _, writer := range ownerProofWriterCases(nil) {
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
