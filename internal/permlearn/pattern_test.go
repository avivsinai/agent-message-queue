package permlearn

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type sharedCorpus struct {
	Version         int    `json:"version"`
	ProjectIdentity string `json:"project_identity"`
	Cases           []struct {
		Name        string          `json:"name"`
		Hook        json.RawMessage `json:"hook"`
		HookText    string          `json:"hook_text"`
		Key         PatternKey      `json:"key"`
		Prefix      string          `json:"prefix,omitempty"`
		Class       RiskClass       `json:"class"`
		Offered     []Kind          `json:"offered"`
		ExactShape  *string         `json:"exact_shape"`
		ExactReason *string         `json:"exact_reason"`
		ExactTool   *string         `json:"exact_tool"`
		Forbidden   []string        `json:"forbidden"`
		Error       bool            `json:"error"`
		Denied      *bool           `json:"denied,omitempty"`
		Project     string          `json:"project,omitempty"`
		Root        string          `json:"root,omitempty"`
	} `json:"cases"`
}

func TestSharedCorpus(t *testing.T) {
	data, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var corpus sharedCorpus
	if err := json.Unmarshal(data, &corpus); err != nil {
		t.Fatal(err)
	}
	if corpus.Version != 3 || corpus.ProjectIdentity == "" || len(corpus.Cases) < 80 {
		t.Fatalf("corpus version %d has %d cases", corpus.Version, len(corpus.Cases))
	}
	// Parsing is pure. A hostile ambient environment cannot select a
	// different store, settings file, or rule set.
	home := t.TempDir()
	if err := os.WriteFile(home+"/keep", []byte("unchanged"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("AM_ROOT", "/untrusted/root")
	t.Setenv("AM_ME", "untrusted")
	t.Cleanup(func() {
		entries, err := os.ReadDir(home)
		if err != nil || len(entries) != 1 || entries[0].Name() != "keep" {
			t.Errorf("Parse wrote HOME entries: %+v, %v", entries, err)
		}
		content, err := os.ReadFile(home + "/keep")
		if err != nil || string(content) != "unchanged" {
			t.Errorf("HOME file changed: %q, %v", content, err)
		}
	})
	for _, tc := range corpus.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
			payload := tc.Hook
			if tc.HookText != "" {
				payload = []byte(tc.HookText)
			}
			root := "/work/project"
			if tc.Root != "" {
				root = tc.Root
			}
			event, err := ParseAtRoot(payload, now, root)
			if tc.Error {
				if err == nil {
					t.Fatal("Parse succeeded, want keep-blocked error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			project := "project"
			if tc.Project != "" {
				project = tc.Project
			}
			if !event.At.Equal(now) || event.Harness != "claude" || event.Project != project {
				t.Fatalf("event metadata = %+v", event)
			}
			if tc.Denied != nil && event.Denied != *tc.Denied {
				t.Fatalf("denied = %t, want %t", event.Denied, *tc.Denied)
			}
			gotKey := Key(event)
			wantKey := PatternKey(projectDigest(root) + strings.TrimPrefix(string(tc.Key), "project"))
			if tc.Key != "" && gotKey != wantKey {
				t.Fatalf("key = %q, want %q (shape %q)", gotKey, wantKey, event.Shape)
			}
			if tc.Key == "" && !strings.HasSuffix(string(gotKey), " | "+string(tc.Class)) {
				t.Fatalf("key %q does not include class %q", gotKey, tc.Class)
			}
			if tc.Prefix != "" && !strings.Contains(string(gotKey), " | Bash "+tc.Prefix+" | ") {
				t.Fatalf("key = %q, want risky prefix %q", gotKey, tc.Prefix)
			}
			if got := Class(event); got != tc.Class {
				t.Fatalf("class = %q, want %q (shape %q)", got, tc.Class, event.Shape)
			}
			if got := Offered(Class(event)); !reflect.DeepEqual(got, tc.Offered) {
				t.Fatalf("offered = %v, want %v", got, tc.Offered)
			}
			if tc.ExactShape != nil && event.Shape != *tc.ExactShape {
				t.Fatalf("shape = %q, want %q", event.Shape, *tc.ExactShape)
			}
			if tc.ExactReason != nil && event.Reason != *tc.ExactReason {
				t.Fatalf("reason = %q, want %q", event.Reason, *tc.ExactReason)
			}
			if tc.ExactTool != nil && event.Tool != *tc.ExactTool {
				t.Fatalf("tool = %q, want %q", event.Tool, *tc.ExactTool)
			}
			if event.Tool == "Bash" && bashCommandShape(event.Shape) != event.Shape {
				t.Fatalf("shape is not stable: %q -> %q", event.Shape, bashCommandShape(event.Shape))
			}
			for _, field := range []string{event.Tool, event.Project, event.Shape, event.Reason, event.Part} {
				if strings.ContainsAny(field, "\x00\x1b") {
					t.Fatalf("control character survived: %q", field)
				}
			}
			raw, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			formatted := fmt.Sprintf("%+v", event)
			for _, secret := range tc.Forbidden {
				if strings.Contains(formatted, secret) || strings.Contains(string(raw), secret) {
					t.Fatalf("raw value was retained: format %+v, JSON %s", event, raw)
				}
			}
			var restored Event
			if err := json.Unmarshal(raw, &restored); err != nil {
				t.Fatal(err)
			}
			if Class(restored) != Class(event) || Key(restored) != Key(event) {
				t.Fatalf("restored classification changed: before %+v, after %+v", event, restored)
			}
		})
	}
}

func TestOfferedFailsClosedForUnknownClasses(t *testing.T) {
	for _, class := range []RiskClass{"", "bogus", RiskUnknown} {
		if got := Offered(class); !reflect.DeepEqual(got, []Kind{KindBlock}) {
			t.Fatalf("Offered(%q) = %v", class, got)
		}
	}
}

func TestEventFieldsAreBounded(t *testing.T) {
	payload := []byte(`{"hook_event_name":"PermissionRequest","tool_name":"` + strings.Repeat("x.", 5000) + `","cwd":"/work/` + strings.Repeat("x.", 5000) + `","tool_input":{}}`)
	event, err := Parse(payload, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	toolLen, projectLen := len([]rune(event.Tool)), len([]rune(event.Project))
	if toolLen == 0 || toolLen > fieldLimit || projectLen == 0 || projectLen > fieldLimit {
		t.Fatalf("field lengths = tool %d project %d", toolLen, projectLen)
	}
}
