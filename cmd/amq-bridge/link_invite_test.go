package main

import (
	"crypto/rand"
	"strings"
	"testing"
)

func TestPairingCommandsRequireOwnerAndNeverPrintToken(t *testing.T) {
	t.Setenv("AM_ME", "worker")
	token := rand.Text()
	for _, args := range [][]string{
		{"invite", "--root", t.TempDir(), "--project", "demo", "--allow", "bot", "--laptop", "worker"},
		{"join", "--root", t.TempDir(), token},
	} {
		err := runLink(args)
		if err == nil || !strings.Contains(err.Error(), "owner terminal") || strings.Contains(err.Error(), token) {
			t.Errorf("link %s should require the owner's terminal without printing the token", args[0])
		}
	}
}
