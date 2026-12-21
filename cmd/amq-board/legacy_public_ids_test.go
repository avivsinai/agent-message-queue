package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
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

func TestLegacyTaskRefreshCommandFindsCurrentAlias(t *testing.T) {
	sweep := newTaskRecoverySweep(t)
	state, err := sweep.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	catalogue := sweep.runRaw(t, "catalogue")
	// Native IDs are the public aliases under test. Private paths and controls stay forbidden.
	check := func(label string, output []byte) {
		t.Helper()
		sweep.checkExcept(t, label, output, "native-task", "claude-list", "codex-goal", "codex-thread")
		for _, class := range []string{"native-task", "claude-list", "codex-goal", "codex-thread"} {
			checkPrivacyMarker(class)
		}
	}
	check("amq-board catalogue", catalogue)
	checked := map[string]bool{}
	for id, task := range state.Tasks {
		for _, raw := range task.Aliases {
			source, _, _ := strings.Cut(raw, ":")
			legacy, ok := legacyNativeAliasForTest(raw)
			if !ok {
				continue
			}
			out, code := sweep.runInputRaw(t, "", "--task", legacy, "--json")
			check("legacy "+legacy, out)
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
			check("current "+current, sweep.runRaw(t, "--task", current, "--json"))
			checked[source] = true
		}
	}
	for _, source := range []string{"claude-tasks", "codex-goals"} {
		if !checked[source] {
			t.Errorf("no %s legacy alias checked", source)
		}
	}
}
