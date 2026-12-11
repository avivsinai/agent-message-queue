package source

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGitHubFailedRecentlyGuardsSavedDetail(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct{ name, detail, want string }{
		{name: "legacy raw", detail: "cache not written: open /private/cache: permission denied", want: "cache not written"},
		{name: "current review failure", detail: "review request search failed", want: "review request search failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cache := DirCache{Dir: t.TempDir()}
			login := CacheKey{Host: "github.com", Repos: []string{"octo-org/demo"}, Account: "octo-owner", Schema: GitHubQuerySchema}
			record := login
			record.Schema = githubFailedSchema
			if err := cache.Put(record, now, []byte(`{"detail":`+strconv.Quote(test.detail)+`}`)); err != nil {
				t.Fatal(err)
			}
			g := GitHub{Cache: cache}
			result, ok := g.failedRecently(login, login.Repos, now)
			if !ok || !strings.Contains(result.Detail, test.want) {
				t.Fatalf("replay = %+v, ok=%v", result, ok)
			}
			if strings.Contains(result.Detail, "/private/cache") {
				t.Fatalf("replay exposed the saved raw path: %q", result.Detail)
			}
		})
	}
}
