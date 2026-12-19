package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFolderBrowserHTTPAuthority(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "write token", run: folderBrowserRequiresWriteToken},
		{name: "method and query", run: folderBrowserRefusesWrongMethodAndUnknownQuery},
		{name: "registered live route", run: folderBrowserUsesRegisteredLiveRoute},
	} {
		t.Run(test.name, test.run)
	}
}

func TestFolderBrowserListings(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "folders and prefix completion", run: folderBrowserListsOnlyFoldersAndCompletesPrefix},
		{name: "macOS privacy probes", run: folderBrowserHomeSkipsMacOSPrivacyProbes},
		{name: "hidden configured root", run: folderBrowserHiddenConfiguredRootHasNameOnly},
	} {
		t.Run(test.name, test.run)
	}
}

func TestFolderBrowserRecentBoundaries(t *testing.T) {
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{name: "trusted roots", run: folderBrowserRecentAndDetectedRepositories},
		{name: "file cap", run: folderBrowserRecentFileCapCountsReads},
		{name: "cancellation", run: folderBrowserRecentScanStopsOnCancellation},
	} {
		t.Run(test.name, test.run)
	}
}

// Token checks could follow filesystem access or accept an empty server token.
func folderBrowserRequiresWriteToken(t *testing.T) {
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
	live.handleFolderBrowser(response, req, "example.com")
	if response.Code != http.StatusForbidden {
		t.Fatalf("duplicate token status = %d", response.Code)
	}
	missingHome := filepath.Join(t.TempDir(), "missing")
	status, _, _ := folderBrowserRequest(t, live, missingHome, "~", "", "wrong")
	if status != http.StatusForbidden {
		t.Fatalf("wrong token with missing HOME status = %d", status)
	}
	t.Setenv("HOME", home)
	req = httptest.NewRequest(http.MethodGet, "http://localhost:1234/read/folders?path=~", nil)
	req.Header.Set("X-AMQ-Write-Token", "")
	response = httptest.NewRecorder()
	emptyTokenLive := &Live{}
	emptyTokenLive.handleFolderBrowser(response, req, "localhost:1234")
	if response.Code != http.StatusForbidden {
		t.Fatalf("empty server token status = %d", response.Code)
	}
	req = httptest.NewRequest(http.MethodGet, "http://evil.example/read/folders?path=~", nil)
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	response = httptest.NewRecorder()
	live.handleFolderBrowser(response, req, "localhost:1234")
	if response.Code != http.StatusForbidden {
		t.Fatalf("wrong host status = %d", response.Code)
	}
}

// Hidden and Library folders appeared in listings.
func folderBrowserListsOnlyFoldersAndCompletesPrefix(t *testing.T) {
	home := t.TempDir()
	for _, path := range []string{"code/storefront", "code/docs-site", "code/sandbox", "code/.hidden", "Library", "library", "LIBRARY"} {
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
	if strings.Contains(body, "secret.txt") || strings.Contains(body, "do not return") || strings.Contains(body, ".hidden") {
		t.Fatalf("file or hidden data leaked: %s", body)
	}
	_, _, homeBody := folderBrowserRequest(t, live, home, "~", "", "write-token")
	if strings.Contains(homeBody, "Library") || strings.Contains(homeBody, "library") {
		t.Fatalf("case-insensitive Library was listed: %s", homeBody)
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

	configured := filepath.Join(home, "configured")
	if err := os.MkdirAll(filepath.Join(configured, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	live.model.Config.TeamRoots = []TeamRepository{{Name: "configured", ProjectRoot: configured}}
	original := folderBrowserGitProbe
	defer func() { folderBrowserGitProbe = original }()
	probed := []string{}
	folderBrowserGitProbe = func(root *os.Root, rel string) bool {
		probed = append(probed, rel)
		return original(root, rel)
	}
	status, payload, _ = folderBrowserRequest(t, live, home, "~/code", "sto", "write-token")
	if status != http.StatusOK {
		t.Fatalf("completion status = %d", status)
	}
	items := folderObjects(t, payload, "folders")
	if len(items) != 1 || items[0]["path"] != "~/code/storefront" {
		t.Fatalf("prefix completion = %#v", items)
	}
	for _, rel := range probed {
		if strings.Split(rel, "/")[0] == "configured" {
			t.Fatalf("prefix request rebuilt recent repositories: %v", probed)
		}
	}
}

// Home listings probed privacy-guarded folders for Git metadata.
func folderBrowserHomeSkipsMacOSPrivacyProbes(t *testing.T) {
	home := t.TempDir()
	for name := range folderMacOSPrivateFolders {
		if err := os.Mkdir(filepath.Join(home, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	live := &Live{WriteToken: "write-token", model: Model{Config: Config{TeamRoots: []TeamRepository{{Name: "documents", ProjectRoot: filepath.Join(home, "Documents")}}}}}
	original := folderBrowserGitProbe
	defer func() { folderBrowserGitProbe = original }()
	folderBrowserGitProbe = func(_ *os.Root, rel string) bool {
		if folderMacOSPrivateFolders[strings.Split(rel, "/")[0]] {
			t.Errorf("probed privacy-guarded path %q", rel)
		}
		return false
	}
	status, payload, body := folderBrowserRequest(t, live, home, "~", "", "write-token")
	if status != http.StatusOK {
		t.Fatalf("home status = %d, body = %s", status, body)
	}
	items := folderObjects(t, payload, "repositories")
	if len(items) != 1 || items[0]["git"] != nil {
		t.Fatalf("unprobed privacy root claimed Git status: %#v", items)
	}
}

// Result limits were inexact and truncated lists were unsorted.
func TestFolderBrowserResultLimitIsExact(t *testing.T) {
	home := t.TempDir()
	parent := filepath.Join(home, "many")
	if err := os.Mkdir(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	for index := folderBrowserResultLimit; index >= 0; index-- {
		if err := os.Mkdir(filepath.Join(parent, fmt.Sprintf("f%03d", index)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	live := &Live{WriteToken: "write-token"}
	status, payload, _ := folderBrowserRequest(t, live, home, "~/many", "", "write-token")
	if status != http.StatusOK || len(folderObjects(t, payload, "folders")) != folderBrowserResultLimit || payload["truncated"] != true {
		t.Fatalf("201-folder response = %#v", payload)
	}
	if names := folderStrings(t, payload, "folders", "name"); !slices.IsSorted(names) {
		t.Fatalf("truncated folders are unsorted: %v", names)
	}
	if err := os.Remove(filepath.Join(parent, fmt.Sprintf("f%03d", folderBrowserResultLimit))); err != nil {
		t.Fatal(err)
	}
	status, payload, _ = folderBrowserRequest(t, live, home, "~/many", "", "write-token")
	if status != http.StatusOK || len(folderObjects(t, payload, "folders")) != folderBrowserResultLimit || payload["truncated"] != false {
		t.Fatalf("exact-limit response = %#v", payload)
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

// Typed paths exposed hidden folders and relative targets escaped the home boundary.
func TestFolderBrowserRefusals(t *testing.T) {
	home := t.TempDir()
	for _, path := range []string{".ssh/keys", "Library/secret", "library/secret", "LIBRARY/secret", "visible/.config/secret", "code", "outside", "relative/path"} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(path)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "secret-folder"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "code", "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "notes.txt"), []byte("private contents"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, path, prefix string
		wantStatus         int
		forbidden          []string
	}{
		{name: "ssh", path: "~/.ssh", wantStatus: http.StatusBadRequest, forbidden: []string{"secret", "keys"}},
		{name: "Library", path: "~/Library", wantStatus: http.StatusBadRequest, forbidden: []string{"secret"}},
		{name: "lowercase library", path: "~/library", wantStatus: http.StatusBadRequest, forbidden: []string{"secret"}},
		{name: "uppercase library", path: "~/LIBRARY", wantStatus: http.StatusBadRequest, forbidden: []string{"secret"}},
		{name: "nested hidden", path: "~/visible/.config", wantStatus: http.StatusBadRequest, forbidden: []string{"secret"}},
		{name: "traversal", path: "~/code/../outside", wantStatus: http.StatusBadRequest},
		{name: "absolute outside", path: filepath.Join(t.TempDir(), "outside"), wantStatus: http.StatusBadRequest},
		{name: "relative path", path: "relative/path", wantStatus: http.StatusBadRequest},
		{name: "prefix traversal", path: "~", prefix: "../", wantStatus: http.StatusBadRequest},
		{name: "symlink escape", path: "~/code/escape", wantStatus: http.StatusBadRequest, forbidden: []string{"secret-folder"}},
		{name: "symlink child omitted", path: "~/code", wantStatus: http.StatusOK, forbidden: []string{"escape"}},
		{name: "file path", path: "~/notes.txt", wantStatus: http.StatusBadRequest, forbidden: []string{"private contents"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, _, body := folderBrowserRequest(t, &Live{WriteToken: "write-token"}, home, test.path, test.prefix, "write-token")
			if status != test.wantStatus {
				t.Fatalf("status = %d, want %d: %s", status, test.wantStatus, body)
			}
			for _, text := range test.forbidden {
				if strings.Contains(body, text) {
					t.Fatalf("response disclosed %q: %s", text, body)
				}
			}
		})
	}
}

// Roots disappeared, and unprobed outside roots claimed Git status.
func folderBrowserRecentAndDetectedRepositories(t *testing.T) {
	home := t.TempDir()
	configured := filepath.Join(home, "configured")
	recent := filepath.Join(home, "recent")
	nonGit := filepath.Join(home, "not-a-repository")
	service := filepath.Join(home, "monorepo", "service")
	evil := filepath.Join(home, "evil")
	outside := t.TempDir()
	for _, path := range []string{configured, recent, nonGit, service, evil, outside} {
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
	if err := os.Mkdir(filepath.Join(evil, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(home, "monorepo", ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	usedAt := time.Date(2026, 12, 19, 6, 30, 0, 0, time.UTC)
	writeFolderTeamAction(t, state, "A-00000000-000000000001", recent, usedAt)
	writeFolderTeamAction(t, state, "A-00000000-000000000002", evil, usedAt.Add(time.Hour))
	live := &Live{WriteToken: "write-token", StoreDir: state, model: Model{Config: Config{TeamRoots: []TeamRepository{
		{Name: "recent", ProjectRoot: recent},
		{Name: "configured", ProjectRoot: configured},
		{Name: "not-git", ProjectRoot: nonGit},
		{Name: "service", ProjectRoot: service},
		{Name: "outside", ProjectRoot: outside},
	}}}}
	status, payload, body := folderBrowserRequest(t, live, home, "~", "", "write-token")
	if status != http.StatusOK {
		t.Fatalf("recent status = %d, body = %s", status, body)
	}
	items := folderObjects(t, payload, "repositories")
	if len(items) != 4 {
		t.Fatalf("repositories = %#v", items)
	}
	// A configured alias did not validate a forged recent path.
	for _, item := range items {
		if item["path"] == "~/evil" {
			t.Fatalf("forged recent path was accepted for a configured alias: %#v", item)
		}
	}
	if items[0]["path"] != "~/recent" || items[0]["used_at"] != usedAt.Format(time.RFC3339Nano) || items[0]["why"] != "Recent team" {
		t.Fatalf("recent repository = %#v", items[0])
	}
	if items[1]["name"] != "outside" || items[1]["path"] != nil || items[1]["git"] != nil || strings.Contains(body, outside) {
		t.Fatalf("outside repository exposed a path: %#v", items[1])
	}
	if items[2]["path"] != "~/configured" || items[2]["why"] != "Configured" || items[2]["used_at"] != nil {
		t.Fatalf("configured repository = %#v", items[2])
	}
	if items[3]["path"] != "~/monorepo/service" || items[3]["git"] != true {
		t.Fatalf("monorepo subfolder = %#v", items[3])
	}
}

// Hidden configured roots disappeared from recent choices.
func folderBrowserHiddenConfiguredRootHasNameOnly(t *testing.T) {
	home := t.TempDir()
	hidden := filepath.Join(home, ".local", "src", "repo")
	if err := os.MkdirAll(filepath.Join(hidden, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	live := &Live{WriteToken: "write-token", model: Model{Config: Config{TeamRoots: []TeamRepository{{Name: "hidden", ProjectRoot: hidden}}}}}
	status, payload, body := folderBrowserRequest(t, live, home, "~", "", "write-token")
	if status != http.StatusOK {
		t.Fatalf("hidden configured root status = %d, body = %s", status, body)
	}
	items := folderObjects(t, payload, "repositories")
	if len(items) != 1 || items[0]["name"] != "hidden" || items[0]["path"] != nil || items[0]["git"] != nil || strings.Contains(body, hidden) {
		t.Fatalf("hidden configured root = %#v", items)
	}
}

// The recent scan cap ignored unrelated owner-action files.
func folderBrowserRecentFileCapCountsReads(t *testing.T) {
	home := t.TempDir()
	completed := filepath.Join(home, "completed")
	refused := filepath.Join(home, "refused")
	for _, path := range []string{completed, refused} {
		if err := os.MkdirAll(filepath.Join(path, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	writeFolderTeamAction(t, state, "A-00000000-000000000001", completed, time.Date(2026, 12, 19, 6, 30, 0, 0, time.UTC))
	writeFolderTeamActionState(t, state, "A-00000001-000000000002", refused, time.Date(2026, 12, 19, 6, 31, 0, 0, time.UTC), "refused")
	for index := 0; index < folderRecentScanLimit; index++ {
		id := fmt.Sprintf("A-%08x-%012x", index+2, index+3)
		record := OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: id, Fingerprint: strings.Repeat("a", 64), State: "complete", Payload: json.RawMessage(`{}`), Terminal: true}
		raw, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(ownerActionPath(state, id), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	live := &Live{WriteToken: "write-token", StoreDir: state, model: Model{Config: Config{TeamRoots: []TeamRepository{{Name: "recent", ProjectRoot: completed}}}}}
	status, payload, body := folderBrowserRequest(t, live, home, "~", "", "write-token")
	if status != http.StatusOK {
		t.Fatalf("recent status = %d, body = %s", status, body)
	}
	items := folderObjects(t, payload, "repositories")
	if len(items) != 1 || items[0]["path"] != "~/completed" || items[0]["why"] != "Configured" {
		t.Fatalf("file cap did not bound reads before the older real record: %#v", items)
	}
}

type folderCancelContext struct {
	context.Context
	remaining int
}

func (c *folderCancelContext) Err() error {
	if c.remaining <= 0 {
		return context.Canceled
	}
	c.remaining--
	return nil
}

// Cancellation did not stop owner-action reads during the scan.
func folderBrowserRecentScanStopsOnCancellation(t *testing.T) {
	state := t.TempDir()
	for index := 0; index < 8; index++ {
		writeFolderTeamAction(t, state, fmt.Sprintf("A-%08x-%012x", index+1, index+1), filepath.Join("/home", "recent"), time.Date(2026, 12, 19, 6, 30, 0, 0, time.UTC))
	}
	ctx := &folderCancelContext{Context: context.Background(), remaining: 3}
	teams, err := readFolderRecentTeams(ctx, state)
	if !errors.Is(err, context.Canceled) || len(teams) >= 8 {
		t.Fatalf("cancelled scan returned %d teams, %v", len(teams), err)
	}
}

func folderBrowserRefusesWrongMethodAndUnknownQuery(t *testing.T) {
	live := &Live{WriteToken: "write-token"}
	req := httptest.NewRequest(http.MethodPost, "/read/folders", nil)
	req.Header.Set("X-AMQ-Write-Token", "write-token")
	response := httptest.NewRecorder()
	live.handleFolderBrowser(response, req, "example.com")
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
	req := httptest.NewRequest(http.MethodGet, "http://localhost:1234/read/folders?"+values.Encode(), nil)
	if token != "" {
		req.Header.Set("X-AMQ-Write-Token", token)
	}
	response := httptest.NewRecorder()
	live.handleFolderBrowser(response, req, "localhost:1234")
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
	writeFolderTeamActionState(t, state, id, projectRoot, created, "complete")
}

func writeFolderTeamActionState(t *testing.T, state, id, projectRoot string, created time.Time, actionState string) {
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
	record := OwnerActionRecord{Version: ownerActionRecordVersion, ActionID: id, Fingerprint: strings.Repeat("a", 64), State: actionState, Payload: payload, Terminal: true}
	if err := store.writeOwnerAction(record); err != nil {
		t.Fatal(err)
	}
}
