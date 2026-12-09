package fsq

import (
	"os"
	"strings"
	"testing"
)

func TestStableGitEnvironmentFiltersOverridesAndKeepsFixtureAuthors(t *testing.T) {
	environ := []string{
		"PATH=/usr/bin", "LANG=C", "GIT_DIR=/other/.git", "GIT_WORK_TREE=/other",
		"GIT_EXEC_PATH=/project/git-helpers", "GIT_CONFIG_PARAMETERS='core.hooksPath=/project/hooks'",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=/project/hooks",
		"git_common_dir=/other/.git", "GIT_INDEX_FILE=/other/index", "GIT_TRACE2_EVENT=/tmp/trace",
		"HOME=/caller", "GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_TEST_NAME=fixture",
		"GIT_CONFIG_NOSYSTEM=0", "GIT_CONFIG_GLOBAL=/caller/config", "GIT_ATTR_NOSYSTEM=0",
	}
	got := StableGitEnvironment(environ, true)
	for _, forbidden := range []string{"GIT_DIR=", "GIT_WORK_TREE=", "GIT_EXEC_PATH=", "GIT_CONFIG_PARAMETERS=", "GIT_CONFIG_COUNT=", "GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_", "GIT_COMMON_DIR=", "GIT_INDEX_FILE=", "GIT_TRACE2_EVENT=", "HOME=", "GIT_AUTHOR_DATE=", "GIT_TEST_NAME="} {
		if containsEnvironment(got, forbidden) {
			t.Fatalf("fixture environment retained %q: %#v", forbidden, got)
		}
	}
	for _, wanted := range []string{"PATH=/usr/bin", "LANG=C", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_ATTR_NOSYSTEM=1"} {
		if !containsExactEnvironment(got, wanted) {
			t.Fatalf("fixture environment lacks %q: %#v", wanted, got)
		}
	}
	if countExactEnvironment(got, "GIT_CONFIG_NOSYSTEM=1") != 1 || countExactEnvironment(got, "GIT_ATTR_NOSYSTEM=1") != 1 {
		t.Fatalf("duplicate system-config switches: %#v", got)
	}
	if containsExactEnvironment(got, "GIT_CONFIG_GLOBAL=/caller/config") || containsExactEnvironment(got, "GIT_ATTR_NOSYSTEM=0") {
		t.Fatalf("caller overrides remain ahead of safe settings: %#v", got)
	}

	got = StableGitEnvironment(environ, false)
	for _, wanted := range []string{"HOME=/caller", "GIT_AUTHOR_DATE=2024-01-02T03:04:05Z", "GIT_TEST_NAME=fixture"} {
		if !containsExactEnvironment(got, wanted) {
			t.Fatalf("production environment dropped %q: %#v", wanted, got)
		}
	}
}

func containsEnvironment(environ []string, prefix string) bool {
	for _, entry := range environ {
		if strings.HasPrefix(strings.ToUpper(entry), strings.ToUpper(prefix)) {
			return true
		}
	}
	return false
}

func containsExactEnvironment(environ []string, value string) bool {
	return countExactEnvironment(environ, value) != 0
}

func countExactEnvironment(environ []string, value string) int {
	count := 0
	for _, entry := range environ {
		if entry == value {
			count++
		}
	}
	return count
}
