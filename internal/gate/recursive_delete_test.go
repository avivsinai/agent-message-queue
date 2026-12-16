package gate

import (
	"encoding/json"
	"strings"
	"testing"
)

func recursiveDeletePolicy(t *testing.T, enabled bool) Policy {
	t.Helper()
	raw := `{"enabled":true}`
	if enabled {
		raw = `{"enabled":true,"require_recursive_delete_approval":true}`
	}
	var policy Policy
	if err := json.Unmarshal([]byte(raw), &policy); err != nil {
		t.Fatal(err)
	}
	return policy
}

func recursiveDeleteFacts(command string) Facts {
	facts := actionFacts(command)
	facts.ResolvedDirectories = map[string]ResolvedDirectory{
		"/workspace/seat":      {Logical: "/workspace/seat", Physical: "/workspace/seat"},
		"/workspace/seat/link": {Logical: "/workspace/seat/link", Physical: "/workspace/outside"},
	}
	return facts
}

func TestRecursiveDeleteApprovalPolicy(t *testing.T) {
	tests := []struct {
		name, command, action string
		optIn, allow          bool
	}{
		{name: "recursive rm", command: "rm -rf build", action: "recursive_delete", optIn: true},
		{name: "recursive flags", command: "rm -fR build", action: "recursive_delete", optIn: true},
		{name: "long option prefix", command: "rm --rec build", action: "recursive_delete", optIn: true},
		{name: "plain file", command: "rm file.txt", optIn: true, allow: true},
		{name: "parent escape", command: "rm -rf ../outside", action: "file_delete_outside_worktree", optIn: true},
		{name: "symlink escape", command: "rm -rf link/build", action: "file_delete_outside_worktree", optIn: true},
		{name: "find delete", command: "find . -delete", action: "recursive_delete", optIn: true},
		{name: "find exec rm", command: `find . -exec rm {} \;`, action: "recursive_delete", optIn: true},
		{name: "git rm recursive", command: "git rm -r build", action: "recursive_delete", optIn: true},
		{name: "interpreter rmtree", command: `python3 -c 'import shutil; shutil.rmtree("build")'`, action: "recursive_delete", optIn: true},
		{name: "node fs.rm", command: `node -e 'require("fs").rm("build",{recursive:true})'`, action: "recursive_delete", optIn: true},
		{name: "rimraf command", command: "npx rimraf build", action: "recursive_delete", optIn: true},
		{name: "direct rimraf", command: "rimraf build", action: "recursive_delete", optIn: true},
		{name: "perl remove_tree", command: `perl -MFile::Path=remove_tree -e 'remove_tree("build")'`, action: "recursive_delete", optIn: true},
		{name: "default off", command: "rm -rf build", allow: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			result, err := Decide(recursiveDeletePolicy(t, tc.optIn), recursiveDeleteFacts(tc.command))
			if tc.allow {
				if err != nil || result.Decision != Allow {
					t.Fatalf("Decide() = %+v, %v; want allow", result, err)
				}
				return
			}
			if err != nil || result.Decision != Ask || !strings.Contains(result.Action, tc.action) {
				t.Fatalf("Decide() = %+v, %v; want ask containing %q", result, err, tc.action)
			}
		})
	}
}
