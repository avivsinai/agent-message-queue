package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func legacyNativeAliasForTest(raw string) (string, bool) {
	source, rest, ok := strings.Cut(raw, ":")
	if !ok || source != "codex-goals" && source != "claude-tasks" {
		return "", false
	}
	separator := strings.LastIndexByte(rest, ':')
	if separator < 0 {
		return "", false
	}
	namespace := rest[:separator]
	sum := sha256.Sum256([]byte("container\x00" + source + "\x00" + namespace))
	return source + ":" + hex.EncodeToString(sum[:6]) + rest[separator:], true
}

func TestClaudeHomeRefreshViewShowsCurrentBindingCommand(t *testing.T) {
	sweep := newPrivacySweep(t)
	cmd := exec.CommandContext(t.Context(), sweep.exe, "--html")
	cmd.Dir, cmd.Env = sweep.dir, sweep.env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("amq-board --html: %v: %s", err, out)
	}
	match := regexp.MustCompile(`--home (container:[0-9a-f]{12})`).FindSubmatch(out)
	if len(match) != 2 {
		t.Fatalf("HTML view has no current Claude bind command: %s", out)
	}
	sum := sha256.Sum256([]byte("container\x00claude-home\x00" + sweep.claudeHome))
	legacy := "container:" + hex.EncodeToString(sum[:6])
	if string(match[1]) == legacy || bytes.Contains(out, []byte(legacy)) {
		t.Fatalf("HTML view still prints retired home reference %q", legacy)
	}
}

func TestLegacyTaskRefreshCommandFindsCurrentAlias(t *testing.T) {
	sweep := newPrivacySweep(t)
	state, err := sweep.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	catalogue := sweep.run(t, "catalogue")
	checked := map[string]bool{}
	for id, task := range state.Tasks {
		for _, raw := range task.Aliases {
			legacy, ok := legacyNativeAliasForTest(raw)
			if !ok {
				continue
			}
			source, _, _ := strings.Cut(raw, ":")
			out, code := sweep.runInput(t, "", "--task", legacy, "--json")
			if code != 2 || !strings.Contains(string(out), "this ID is from an older board version; run amq-board catalogue to get the current one") {
				t.Fatalf("legacy %s exited %d: %s", source, code, out)
			}
			var current string
			for _, entry := range sweep.catalogue {
				if entry.ID != id {
					continue
				}
				for _, alias := range entry.Aliases {
					if strings.HasPrefix(alias, source+":") && alias != legacy {
						current = alias
					}
				}
			}
			if current == "" || !bytes.Contains(catalogue, []byte(current)) {
				t.Fatalf("printed refresh command did not find current %s alias %q", source, current)
			}
			sweep.run(t, "--task", current, "--json")
			checked[source] = true
		}
	}
	for _, source := range []string{"codex-goals", "claude-tasks"} {
		if !checked[source] {
			t.Errorf("no %s legacy alias checked", source)
		}
	}
}
