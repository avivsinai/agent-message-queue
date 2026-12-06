package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A relay is silent for every input and writes a changed reading once.
func TestStatuslineRelaysChangedReadingWithoutOutput(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	transcript := filepath.Join(home, "claude", "projects", "work", "one.jsonl")
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(transcript)), 0o700); err != nil {
		t.Fatal(err)
	}
	payload := `{"transcript_path":` + quoted(transcript) + `,"rate_limits":{"five_hour":{"used_percentage":12.5,"resets_at":2000000000},"seven_day":{"used_percentage":50,"resets_at":2000000001}}}`
	path := filepath.Join(home, ".amq", "usage", "claude-statusline-v1.json")
	var out bytes.Buffer
	if code := runWithIO([]string{"statusline"}, strings.NewReader(payload), &out); code != 0 || out.Len() != 0 {
		t.Fatalf("first relay: exit %d, output %q", code, out.Bytes())
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := before.Mode().Perm(); got != 0o600 {
		t.Fatalf("mode = %o; want 600", got)
	}
	if code := runWithIO([]string{"statusline"}, strings.NewReader(payload), &out); code != 0 || out.Len() != 0 {
		t.Fatalf("unchanged relay: exit %d, output %q", code, out.Bytes())
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !before.ModTime().Equal(after.ModTime()) {
		t.Fatalf("unchanged reading rewrote cache: %v -> %v", before.ModTime(), after.ModTime())
	}
}

// Malformed input and input without a documented transcript leave no cache.
func TestStatuslineBadInputIsSilent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, input := range []string{"{", `{"rate_limits":{"five_hour":{"used_percentage":10}}}`} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		var out bytes.Buffer
		if code := runWithIO([]string{"statusline"}, strings.NewReader(input), &out); code != 0 || out.Len() != 0 {
			t.Fatalf("input %q: exit %d, output %q", input, code, out.Bytes())
		}
		if _, err := os.Stat(filepath.Join(home, ".amq")); !os.IsNotExist(err) {
			t.Fatalf("bad input created AMQ home: %v", err)
		}
	}
	path := filepath.Join(home, ".amq", "usage", "claude-statusline-v1.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("bad input created cache: %v", err)
	}
	if code := run([]string{"statusline"}); code != 0 {
		t.Fatalf("nil stdin: exit %d", code)
	}
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
