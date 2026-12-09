package fsq

import (
	"os"
	"strings"
)

// StableGitEnvironment removes repository and identity overrides inherited
// from a caller. Each command must still select its repository explicitly.
// After the scrub, PATH and ordinary process settings remain available.
// Test fixtures also keep their commit metadata and temporary home overrides.
func StableGitEnvironment(environ []string, testFixture bool) []string {
	fixturePrefix := "GIT_TEST_"
	fixtureNames := map[string]struct{}{
		"GIT_AUTHOR_NAME": {}, "GIT_AUTHOR_EMAIL": {}, "GIT_AUTHOR_DATE": {},
		"GIT_COMMITTER_NAME": {}, "GIT_COMMITTER_EMAIL": {}, "GIT_COMMITTER_DATE": {},
		"EMAIL": {}, "HOME": {}, "XDG_CONFIG_HOME": {},
	}
	blocked := map[string]struct{}{
		"GIT_DIR": {}, "GIT_WORK_TREE": {}, "GIT_COMMON_DIR": {},
		"GIT_INDEX_FILE": {}, "GIT_OBJECT_DIRECTORY": {}, "GIT_ALTERNATE_OBJECT_DIRECTORIES": {},
		"GIT_NAMESPACE": {}, "GIT_CEILING_DIRECTORIES": {}, "GIT_DISCOVERY_ACROSS_FILESYSTEM": {},
		"GIT_CONFIG": {}, "GIT_CONFIG_PARAMETERS": {}, "GIT_CONFIG_COUNT": {}, "GIT_CONFIG_GLOBAL": {},
		"GIT_SHALLOW_FILE": {}, "GIT_ATTR_SOURCE": {}, "GIT_REPLACE_REF_BASE": {},
		"GIT_EXEC_PATH": {}, "GIT_TEMPLATE_DIR": {}, "GIT_ATTR_NOSYSTEM": {},
	}
	out := make([]string, 0, len(environ)+3)
	for _, entry := range environ {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(key)
		if _, skip := blocked[upper]; skip {
			continue
		}
		if strings.HasPrefix(upper, "GIT_CONFIG_KEY_") || strings.HasPrefix(upper, "GIT_CONFIG_VALUE_") {
			continue
		}
		if upper == "GIT_CONFIG_NOSYSTEM" || strings.HasPrefix(upper, "GIT_TRACE") ||
			(testFixture && strings.HasPrefix(upper, fixturePrefix)) {
			continue
		}
		if _, keep := fixtureNames[upper]; testFixture && keep {
			continue
		}
		out = append(out, entry)
	}
	return append(out,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
	)
}
