package board

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFolderBrowserRequiresWriteToken(t *testing.T) {
	home := t.TempDir()
	live := &Live{WriteToken: "write-token"}
	for _, test := range []struct {
		name  string
		token string
		want  int
	}{
		{name: "missing", want: http.StatusForbidden},
		{name: "wrong", token: "wrong", want: http.StatusForbidden},
		{name: "valid", token: "write-token", want: http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, _, _ := folderBrowserRequest(t, live, home, "~", "", test.token)
			if status != test.want {
				t.Fatalf("status = %d, want %d", status, test.want)
			}
		})
	}
	req := httptest.NewRequest(http.MethodGet, "/read/folders?path=~", nil)
	req.Header.Add("X-AMQ-Write-Token", "write-token")
	req.Header.Add("X-AMQ-Write-Token", "write-token")
	response := httptest.NewRecorder()
	live.handleFolderBrowser(response, req)
	if response.Code != http.StatusForbidden {
		t.Fatalf("duplicate token status = %d", response.Code)
	}
}

func TestFolderBrowserListsOnlyFoldersAndCompletesPrefix(t *testing.T) {
	home := t.TempDir()
	for _, path := range []string{"code/storefront", "code/docs-site", "code/sandbox"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(path)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(home, "code", "storefront", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "code", "docs-site", ".git"), []byte("gitdir: /fake/worktree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "code", "secret.txt"), []byte("do not return file names or contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	live := &Live{WriteToken: "write-token"}
	status, payload, body := folderBrowserRequest(t, live, home, "~/code", "", "write-token")
	if status != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", status, body)
	}
	if got := folderStrings(t, payload, "folders", "name"); strings.Join(got, ",") != "docs-site,sandbox,storefront" {
		t.Fatalf("folders = %v", got)
	}
	if strings.Contains(body, "secret.txt") || strings.Contains(body, "do not return") {
		t.Fatalf("file data leaked: %s", body)
	}
	for _, item := range folderObjects(t, payload, "folders") {
		if item["name"] == "sandbox" && item["git"] != false {
			t.Fatalf("non-repository marked Git: %#v", item)
		}
		if (item["name"] == "storefront" || item["name"] == "docs-site") && item["git"] != true {
			t.Fatalf("repository not marked Git: %#v", item)
		}
	}
	if payload["parent"] != "~" {
		t.Fatalf("parent = %#v", payload["parent"])
	}

	status, payload, _ = folderBrowserRequest(t, live, home, "~/code", "sto", "write-token")
	if status != http.StatusOK {
		t.Fatalf("completion status = %d", status)
	}
	items := folderObjects(t, payload, "folders")
	if len(items) != 1 || items[0]["path"] != "~/code/storefront" {
		t.Fatalf("prefix completion = %#v", items)
	}
}

func TestFolderBrowserAllowsSymlinkWithinHome(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	live := &Live{WriteToken: "write-token"}
	status, payload, body := folderBrowserRequest(t, live, home, "~/link", "", "write-token")
	if status != http.StatusOK || payload["path"] != "~/link" {
		t.Fatalf("internal symlink status = %d, payload = %#v, body = %s", status, payload, body)
	}
}

func TestFolderBrowserRefusesTraversalAndOutsideHome(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "code"), 0o700); err != nil {
		t.Fatal(err)
	}
	live := &Live{WriteToken: "write-token"}
	for _, path := range []string{"~/code/../outside", filepath.Join(t.TempDir(), "outside"), "relative/path"} {
		status, _, body := folderBrowserRequest(t, live, home, path, "", "write-token")
		if status != http.StatusBadRequest {
			t.Fatalf("path %q status = %d, body = %s", path, status, body)
		}
	}
	status, _, _ := folderBrowserRequest(t, live, home, "~", "../", "write-token")
	if status != http.StatusBadRequest {
		t.Fatalf("prefix traversal status = %d", status)
	}
}

func TestFolderBrowserRefusesSymlinkEscape(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "code"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outside, "secret-folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "code", "escape")); err != nil {
		t.Fatal(err)
	}
	live := &Live{WriteToken: "write-token"}
	status, _, body := folderBrowserRequest(t, live, home, "~/code/escape", "", "write-token")
	if status != http.StatusBadRequest || strings.Contains(body, "secret-folder") {
		t.Fatalf("symlink escape status = %d, body = %s", status, body)
	}
	status, _, body = folderBrowserRequest(t, live, home, "~/code", "", "write-token")
	if status != http.StatusOK || strings.Contains(body, "escape") {
		t.Fatalf("symlink child listed: status = %d, body = %s", status, body)
	}
}

func TestFolderBrowserRefusesFilePath(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("private contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	live := &Live{WriteToken: "write-token"}
	status, _, body := folderBrowserRequest(t, live, home, "~/notes.txt", "", "write-token")
	if status != http.StatusBadRequest || strings.Contains(body, "private contents") {
		t.Fatalf("file path status = %d, body = %s", status, body)
	}
}

func TestFolderBrowserRecentAndDetectedRepositories(t *testing.T) {
	home := t.TempDir()
	configured := filepath.Join(home, "configured")
	recent := filepath.Join(home, "recent")
	nonGit := filepath.Join(home, "not-a-repository")
	outside := t.TempDir()
	for _, path := range []string{configured, recent, nonGit, outside} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(configured, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(recent, ".git"), []byte("gitdir: /fake/worktree\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(outside, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	usedAt := time.Date(2026, 12, 19, 6, 30, 0, 0, time.UTC)
	writeFolderTeamAction(t, state, "A-00000000-000000000001", recent, usedAt)
	live := &Live{WriteToken: "write-token", model: Model{Dir: state, Config: Config{TeamRoots: []TeamRepository{
		{Name: "configured", ProjectRoot: configured},
		{Name: "not-git", ProjectRoot: nonGit},
		{Name: "outside", ProjectRoot: outside},
	}}}}
	status, payload, body := folderBrowserRequest(t, live, home, "~", "", "write-token")
	if status != http.StatusOK {
		t.Fatalf("recent status = %d, body = %s", status, body)
	}
	items := folderObjects(t, payload, "repositories")
	if len(items) != 2 {
		t.Fatalf("repositories = %#v", items)
	}
	if items[0]["path"] != "~/recent" || items[0]["used_at"] != usedAt.Format(time.RFC3339Nano) || items[0]["why"] != "Recent team" {
		t.Fatalf("recent repository = %#v", items[0])
	}
	if items[1]["path"] != "~/configured" || items[1]["why"] != "Configured" || items[1]["used_at"] != nil {
		t.Fatalf("configured repository = %#v", items[1])
	}
}

func TestFolderBrowserRefusesWrongMethodAndUnknownQuery(t *testing.T) {
	live := &Live{WriteToken: "write-token"}
	req := httptest.NewRequest(http.MethodPost, "/read/folders", nil)
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	response := httptest.NewRecorder()
	live.handleFolderBrowser(response, req)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d", response.Code)
	}
	status, _, _ := folderBrowserRequestValues(t, live, t.TempDir(), url.Values{"path": {"~"}, "unknown": {"value"}}, "write-token")
	if status != http.StatusBadRequest {
		t.Fatalf("unknown query status = %d", status)
	}
}

func folderBrowserRequest(t *testing.T, live *Live, home, path, prefix, token string) (int, map[string]any, string) {
	t.Helper()
	values := url.Values{"path": {path}}
	if prefix != "" {
		values.Set("prefix", prefix)
	}
	return folderBrowserRequestValues(t, live, home, values, token)
}

func folderBrowserRequestValues(t *testing.T, live *Live, home string, values url.Values, token string) (int, map[string]any, string) {
	t.Helper()
	t.Setenv("HOME", home)
	req := httptest.NewRequest(http.MethodGet, "/read/folders?"+values.Encode(), nil)
	if token != "" {
		req.Header.Set("X-AMQ-Write-Token", token)
	}
	response := httptest.NewRecorder()
	live.handleFolderBrowser(response, req)
	var payload map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not JSON: %v; body = %q", err, response.Body.String())
	}
	return response.Code, payload, response.Body.String()
}

func folderObjects(t *testing.T, payload map[string]any, key string) []map[string]any {
	t.Helper()
	raw, ok := payload[key].([]any)
	if !ok {
		t.Fatalf("%s is not an array: %#v", key, payload[key])
	}
	items := make([]map[string]any, 0, len(raw))
	for _, value := range raw {
		item, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("%s item is not an object: %#v", key, value)
		}
		items = append(items, item)
	}
	return items
}

func folderStrings(t *testing.T, payload map[string]any, key, field string) []string {
	t.Helper()
	items := folderObjects(t, payload, key)
	values := make([]string, 0, len(items))
	for _, item := range items {
		text, ok := item[field].(string)
		if !ok {
			t.Fatalf("%s.%s is not a string: %#v", key, field, item[field])
		}
		values = append(values, text)
	}
	return values
}

func writeFolderTeamAction(t *testing.T, state, id, projectRoot string, created time.Time) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"version":    2,
		"request":    map[string]any{"name": "recent-team", "repository": "recent"},
		"repository": map[string]any{"name": "recent", "project_root": projectRoot},
		"created":    created,
	})
	if err != nil {
		t.Fatal(err)
	}
	store := Store{Dir: state}
	if err := os.MkdirAll(filepath.Join(state, "owner-actions"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: id, Fingerprint: strings.Repeat("a", 64), State: OwnerActionDone, Payload: payload, Terminal: true}
	if err := store.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
}
