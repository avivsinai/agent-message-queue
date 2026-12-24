package zapworktree

import (
	"slices"
	"testing"
)

// A seal without project configuration must not excuse any other difference,
// nor a configuration file that the seal does name (agent-message-queue-bfgy).
func TestOnlyUnsealedProjectConfigurationLeavesTheComparison(t *testing.T) {
	current := ZapWorktreeEntry{
		Files:  []ZapWorktreeFile{{Path: ".amqrc"}, {Path: "app.txt"}, {Path: "sub/.amqrc"}},
		Absent: []string{".amq/launch.json", ".amq/other.json"},
	}
	for _, tc := range []struct {
		name          string
		sealed        ZapWorktreeEntry
		files, absent []string
	}{
		{"named nowhere", ZapWorktreeEntry{}, []string{"app.txt", "sub/.amqrc"}, []string{".amq/other.json"}},
		{"named as file", ZapWorktreeEntry{Files: []ZapWorktreeFile{{Path: ".amqrc"}}}, []string{".amqrc", "app.txt", "sub/.amqrc"}, []string{".amq/other.json"}},
		{"named as absent", ZapWorktreeEntry{Absent: []string{".amqrc", ".amq/launch.json"}}, []string{".amqrc", "app.txt", "sub/.amqrc"}, []string{".amq/launch.json", ".amq/other.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := withoutUnsealedProjectConfig(current, tc.sealed)
			var files []string
			for _, file := range got.Files {
				files = append(files, file.Path)
			}
			if !slices.Equal(files, tc.files) || !slices.Equal(got.Absent, tc.absent) {
				t.Fatalf("compared files %v absent %v, want %v and %v", files, got.Absent, tc.files, tc.absent)
			}
		})
	}
}
