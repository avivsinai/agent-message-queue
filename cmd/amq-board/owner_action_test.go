package main

import "testing"

func TestAllowlistedOwnerArgv(t *testing.T) {
	t.Parallel()
	for _, good := range [][]string{
		{"amq", "send", "--me", "user", "--to", "worker", "--kind", "todo", "--body", "-", "--json"},
		{"amq", "instruction", "show", "capture-1", "--me", "user", "--json"},
	} {
		if !allowlistedOwnerArgv(good) {
			t.Errorf("allowlistedOwnerArgv(%q) = false, want true", good)
		}
	}
	for _, bad := range [][]string{
		{"sh", "-c", "amq send --me user"},
		// The board page has no work controls: work is assigned and finished from the terminal.
		{"amq", "dispatch", "assign", "proj-1", "--me", "user", "--to", "worker", "--json"},
		{"amq", "dispatch", "move", "proj-1", "--me", "user", "--to", "worker", "--reason", "handoff", "--json"},
		{"amq", "dispatch", "finish", "proj-1", "--me", "user", "--pr", "10", "--json"},
		{"amq", "instruction", "show", "--help", "--me", "user", "--json"},
		{"amq", "doctor", "--me", "user"},
	} {
		if allowlistedOwnerArgv(bad) {
			t.Errorf("allowlistedOwnerArgv(%q) = true, want false", bad)
		}
	}
}
