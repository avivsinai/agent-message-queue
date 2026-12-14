//go:build darwin

package passkey

import (
	"slices"
	"testing"
)

func TestKeychainSaveArgsTrustOnlyNamedExecutable(t *testing.T) {
	args := keychainSaveArgs("/signed/amq-board", "metadata")
	if slices.Contains(args, "-A") {
		t.Fatalf("save args allow all applications: %q", args)
	}
	var trusted []string
	for index, arg := range args {
		if arg == "-T" && index+1 < len(args) {
			trusted = append(trusted, args[index+1])
		}
	}
	if !slices.Equal(trusted, []string{"", "/signed/amq-board"}) {
		t.Fatalf("trusted applications = %q", trusted)
	}
}
