package source_test

import (
	"os"
	"path/filepath"
	"testing"
)

var sourceTestLabelKey = []byte("0123456789abcdef0123456789abcdef")

func TestMain(m *testing.M) {
	realHome, err := os.UserHomeDir()
	if err != nil {
		panic(err)
	}
	realKey := filepath.Join(realHome, ".amq", "board-label-key")
	before, beforeErr := os.Stat(realKey)
	if beforeErr != nil && !os.IsNotExist(beforeErr) {
		panic(beforeErr)
	}
	home, err := os.MkdirTemp("", "amq-board-source-label-tests-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("HOME", home); err != nil {
		panic(err)
	}
	if err := os.Setenv("USERPROFILE", home); err != nil {
		panic(err)
	}
	if err := os.Mkdir(filepath.Join(home, ".amq"), 0o700); err != nil {
		panic(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".amq", "board-label-key"), sourceTestLabelKey, 0o600); err != nil {
		panic(err)
	}
	code := m.Run()
	after, afterErr := os.Stat(realKey)
	switch {
	case afterErr != nil && !os.IsNotExist(afterErr):
		panic(afterErr)
	case beforeErr == nil && afterErr != nil,
		beforeErr != nil && afterErr == nil,
		beforeErr == nil && afterErr == nil && (before.Size() != after.Size() || before.ModTime() != after.ModTime() || !os.SameFile(before, after)):
		panic("test touched the real board label key")
	}
	_ = os.RemoveAll(home)
	os.Exit(code)
}
