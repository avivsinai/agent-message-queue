package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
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

var (
	legacyAliasCoverage   = map[string]bool{}
	legacyAliasCoverageMu sync.Mutex
)

func checkLegacyAliasCoverage() error {
	legacyAliasCoverageMu.Lock()
	defer legacyAliasCoverageMu.Unlock()
	if len(legacyAliasCoverage) == 0 {
		return nil
	}
	for _, source := range []string{"claude-tasks", "codex-goals"} {
		if !legacyAliasCoverage[source] {
			return errors.New("no " + source + " legacy alias checked")
		}
	}
	return nil
}

func testLegacyTaskRefreshCommandFindsCurrentAlias(t *testing.T) {
	selectedSource := map[string]string{"TestLegacyTaskRefreshCommandFindsCurrentAliasForClaude": "claude-tasks", "TestLegacyTaskRefreshCommandFindsCurrentAliasForCodex": "codex-goals"}[t.Name()]
	sweep := newTaskRecoverySweepForSources(t, selectedSource)
	state, err := sweep.store.Read()
	if err != nil {
		t.Fatal(err)
	}
	catalogue := sweep.run(t, "catalogue")
	checked := map[string]bool{}
	for id, task := range state.Tasks {
		for _, raw := range task.Aliases {
			source, _, _ := strings.Cut(raw, ":")
			if source != selectedSource {
				continue
			}
			legacy, ok := legacyNativeAliasForTest(raw)
			if !ok {
				continue
			}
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
	if !checked[selectedSource] {
		t.Errorf("no %s legacy alias checked", selectedSource)
	}
	legacyAliasCoverageMu.Lock()
	legacyAliasCoverage[selectedSource] = true
	legacyAliasCoverageMu.Unlock()
}

func TestLegacyTaskRefreshCommandFindsCurrentAliasForClaude(t *testing.T) {
	testLegacyTaskRefreshCommandFindsCurrentAlias(t)
}

func TestLegacyTaskRefreshCommandFindsCurrentAliasForCodex(t *testing.T) {
	testLegacyTaskRefreshCommandFindsCurrentAlias(t)
}
