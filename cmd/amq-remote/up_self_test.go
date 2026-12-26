package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestUpExplicitSelfKeepsOverrideAndDisablesRefresh(t *testing.T) {
	root := mkQueue(t, t.TempDir())
	sp := &fakeSpawner{procs: []fakeProc{{code: 0}}}
	var stderr bytes.Buffer
	var image string
	factory := func(self string) spawner {
		image = self
		return sp
	}
	code, err := up([]string{"--root", root, "--registry", root + "/registry.json", "--self", "/usr/bin/true", "--max-restarts", "1"}, &bytes.Buffer{}, &stderr, factory)
	if code != 0 || err != nil {
		t.Fatalf("code=%d err=%v; a one-shot child must exit cleanly", code, err)
	}
	if image != "/usr/bin/true" {
		t.Fatalf("child image = %q, want explicit --self", image)
	}
	if got := strings.Join(sp.args, " "); !strings.Contains(got, "--no-self-upgrade") {
		t.Fatalf("serve args = %q, want the refresh kill switch", got)
	}
	if !strings.Contains(stderr.String(), "--self names the serve image; self-refresh is off for this run") {
		t.Fatalf("missing truthful diagnostic: %q", stderr.String())
	}
}
