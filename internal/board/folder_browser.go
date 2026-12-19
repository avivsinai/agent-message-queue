package board

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	folderBrowserResultLimit = 200
	folderBrowserScanLimit   = 4096
	folderRecentScanLimit    = 256
)

type folderRepository struct {
	name   string
	path   string
	why    string
	git    bool
	usedAt time.Time
}

// handleFolderBrowser serves local folder names only. The route token guards
// the board; the separate write token is required before any path is read.
func (l *Live) handleFolderBrowser(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; base-uri 'none'")
	if l.WriteToken == "" || len(r.Header.Values("X-AMQ-Write-Token")) != 1 ||
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-AMQ-Write-Token")), []byte(l.WriteToken)) != 1 {
		writeFolderBrowserError(w, http.StatusForbidden, "write token required")
		return
	}
	if r.Method != http.MethodGet {
		h.Set("Allow", http.MethodGet)
		writeFolderBrowserError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !folderBrowserQueryValid(query) {
		writeFolderBrowserError(w, http.StatusBadRequest, "unsupported folder query")
		return
	}
	prefix := query.Get("prefix")
	if prefix == ".." || strings.ContainsAny(prefix, "/\\") || strings.ContainsFunc(prefix, unicode.IsControl) {
		writeFolderBrowserError(w, http.StatusBadRequest, "invalid folder prefix")
		return
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" || !filepath.IsAbs(home) {
		writeFolderBrowserError(w, http.StatusInternalServerError, "home folder unavailable")
		return
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		writeFolderBrowserError(w, http.StatusInternalServerError, "home folder unavailable")
		return
	}
	defer func() { _ = root.Close() }()
	view := l.currentView()
	repositories := folderRecentRepositories(root, view.model.Config.TeamRoots, view.model.Dir)
	requested := query.Get("path")
	if requested == "" {
		requested = "~"
	}
	rel, directory, err := openFolderBrowserDirectory(root, requested)
	if err != nil {
		writeFolderBrowserError(w, http.StatusBadRequest, "invalid folder path")
		return
	}
	defer func() { _ = directory.Close() }()
	folders, truncated, err := readFolderBrowserEntries(r, root, rel, directory, prefix)
	if err != nil {
		writeFolderBrowserError(w, http.StatusForbidden, "folder cannot be read")
		return
	}
	response := map[string]any{
		"path": folderBrowserDisplayPath(rel), "repositories": folderRepositoryJSON(repositories),
		"folders": folders, "truncated": truncated,
	}
	if parent := folderBrowserParent(rel); parent != "" {
		response["parent"] = parent
	}
	h.Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

func folderBrowserQueryValid(query url.Values) bool {
	for key, values := range query {
		if key != "path" && key != "prefix" || len(values) != 1 {
			return false
		}
	}
	return true
}

func folderBrowserRelative(home, input string) (string, error) {
	if input == "" || strings.ContainsFunc(input, unicode.IsControl) {
		return "", errors.New("empty or control path")
	}
	for _, component := range strings.Split(strings.ReplaceAll(input, "\\", "/"), "/") {
		if component == ".." {
			return "", errors.New("parent traversal")
		}
	}
	var rel string
	switch {
	case input == "~":
		rel = "."
	case strings.HasPrefix(input, "~/"):
		rel = filepath.Clean(filepath.FromSlash(input[2:]))
	case filepath.IsAbs(input):
		var err error
		rel, err = filepath.Rel(home, input)
		if err != nil {
			return "", err
		}
	default:
		return "", errors.New("path is not absolute")
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("path leaves home")
	}
	if rel == "" {
		rel = "."
	}
	return filepath.ToSlash(rel), nil
}

func openFolderBrowserDirectory(root *os.Root, input string) (string, *os.File, error) {
	rel, err := folderBrowserRelative(root.Name(), input)
	if err != nil {
		return "", nil, err
	}
	directory, err := root.Open(rel)
	if err != nil {
		return "", nil, err
	}
	info, err := directory.Stat()
	if err != nil || !info.IsDir() {
		_ = directory.Close()
		return "", nil, errors.New("not a folder")
	}
	return rel, directory, nil
}

func readFolderBrowserEntries(r *http.Request, root *os.Root, rel string, directory *os.File, prefix string) ([]map[string]any, bool, error) {
	folders := []map[string]any{}
	scanned := 0
	truncated := false
	for scanned < folderBrowserScanLimit && len(folders) < folderBrowserResultLimit {
		if r.Context().Err() != nil {
			return nil, false, r.Context().Err()
		}
		entries, err := directory.ReadDir(128)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
		for _, entry := range entries {
			scanned++
			name := entry.Name()
			if entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() || strings.HasPrefix(name, ".") || !folderBrowserPrefix(name, prefix) {
				if scanned >= folderBrowserScanLimit {
					break
				}
				continue
			}
			child := path.Join(rel, name)
			info, err := root.Stat(child)
			if err != nil {
				return nil, false, err
			}
			if info.IsDir() {
				folders = append(folders, map[string]any{
					"name": name, "path": folderBrowserDisplayPath(child), "git": folderBrowserGit(root, child),
				})
			}
			if scanned >= folderBrowserScanLimit || len(folders) >= folderBrowserResultLimit {
				break
			}
		}
		if len(entries) == 0 {
			break
		}
	}
	if scanned >= folderBrowserScanLimit || len(folders) >= folderBrowserResultLimit {
		truncated = true
	}
	slices.SortFunc(folders, func(a, b map[string]any) int {
		return strings.Compare(a["name"].(string), b["name"].(string))
	})
	return folders, truncated, nil
}

func folderBrowserPrefix(name, prefix string) bool {
	return prefix == "" || strings.HasPrefix(strings.ToLower(name), strings.ToLower(prefix))
}

func folderBrowserGit(root *os.Root, rel string) bool {
	info, err := root.Stat(path.Join(rel, ".git"))
	return err == nil && (info.IsDir() || info.Mode().IsRegular())
}

func folderBrowserDisplayPath(rel string) string {
	if rel == "." || rel == "" {
		return "~"
	}
	return "~/" + strings.TrimPrefix(rel, "./")
}

func folderBrowserParent(rel string) string {
	if rel == "." || rel == "" {
		return ""
	}
	parent := path.Dir(rel)
	if parent == "." {
		return "~"
	}
	return folderBrowserDisplayPath(parent)
}

func folderRecentRepositories(root *os.Root, configured []TeamRepository, state string) []folderRepository {
	candidates := make([]folderRepository, 0, len(configured))
	for _, recent := range readFolderRecentTeams(state) {
		if repository, ok := folderRepositoryAt(root, recent.projectRoot); ok {
			repository.name = recent.name
			repository.why = "Recent team"
			repository.usedAt = recent.created
			candidates = append(candidates, repository)
		}
	}
	for _, configured := range configured {
		if repository, ok := folderRepositoryAt(root, configured.ProjectRoot); ok {
			repository.name = configured.Name
			repository.why = "Configured"
			candidates = append(candidates, repository)
		}
	}
	byPath := map[string]folderRepository{}
	for _, candidate := range candidates {
		current, found := byPath[candidate.path]
		if !found || candidate.usedAt.After(current.usedAt) {
			byPath[candidate.path] = candidate
		}
	}
	repositories := make([]folderRepository, 0, len(byPath))
	for _, repository := range byPath {
		repositories = append(repositories, repository)
	}
	slices.SortFunc(repositories, func(a, b folderRepository) int {
		if !a.usedAt.Equal(b.usedAt) {
			return b.usedAt.Compare(a.usedAt)
		}
		return strings.Compare(a.path, b.path)
	})
	return repositories
}

type folderRecentTeam struct {
	name        string
	projectRoot string
	created     time.Time
}

func readFolderRecentTeams(state string) []folderRecentTeam {
	if state == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(state, "owner-actions"))
	if err != nil {
		return nil
	}
	store := Store{Dir: state}
	teams := []folderRecentTeam{}
	scanned := 0
	for index := len(entries) - 1; index >= 0 && scanned < folderRecentScanLimit; index-- {
		entry := entries[index]
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if entry.Type()&os.ModeSymlink != 0 || !ok || !validOwnerActionID(id) {
			continue
		}
		scanned++
		record, found, err := store.readOwnerAction(id)
		if err != nil || !found || len(record.Payload) == 0 {
			continue
		}
		team, ok := decodeFolderRecentTeam(record.Payload)
		if ok {
			teams = append(teams, team)
		}
	}
	return teams
}

func decodeFolderRecentTeam(raw json.RawMessage) (folderRecentTeam, bool) {
	var document map[string]json.RawMessage
	if json.Unmarshal(raw, &document) != nil {
		return folderRecentTeam{}, false
	}
	var version int
	if json.Unmarshal(document["version"], &version) != nil || version != 1 && version != 2 {
		return folderRecentTeam{}, false
	}
	var request map[string]json.RawMessage
	var requestName, requestRepository string
	if json.Unmarshal(document["request"], &request) != nil ||
		json.Unmarshal(request["name"], &requestName) != nil || requestName == "" ||
		json.Unmarshal(request["repository"], &requestRepository) != nil || requestRepository == "" {
		return folderRecentTeam{}, false
	}
	var repository map[string]json.RawMessage
	var name, projectRoot string
	if json.Unmarshal(document["repository"], &repository) != nil ||
		json.Unmarshal(repository["name"], &name) != nil || name == "" ||
		json.Unmarshal(repository["project_root"], &projectRoot) != nil || projectRoot == "" {
		return folderRecentTeam{}, false
	}
	var created time.Time
	if json.Unmarshal(document["created"], &created) != nil || created.IsZero() {
		return folderRecentTeam{}, false
	}
	return folderRecentTeam{name: name, projectRoot: projectRoot, created: created}, true
}

func folderRepositoryAt(root *os.Root, projectRoot string) (folderRepository, bool) {
	rel, directory, err := openFolderBrowserDirectory(root, projectRoot)
	if err != nil {
		return folderRepository{}, false
	}
	_ = directory.Close()
	if !folderBrowserGit(root, rel) {
		return folderRepository{}, false
	}
	return folderRepository{path: folderBrowserDisplayPath(rel), git: true}, true
}

func folderRepositoryJSON(repositories []folderRepository) []map[string]any {
	items := make([]map[string]any, 0, len(repositories))
	for _, repository := range repositories {
		item := map[string]any{
			"name": repository.name, "path": repository.path, "why": repository.why, "git": repository.git,
		}
		if !repository.usedAt.IsZero() {
			item["used_at"] = repository.usedAt.UTC().Format(time.RFC3339Nano)
		}
		items = append(items, item)
	}
	return items
}

func writeFolderBrowserError(w http.ResponseWriter, status int, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}
