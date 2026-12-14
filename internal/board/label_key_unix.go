//go:build !windows

package board

import "os"

func validBoardLabelKeyMode(mode os.FileMode) bool { return mode.Perm() == 0o600 }

func validBoardLabelKeyParentMode(mode os.FileMode) bool { return mode.Perm() == 0o700 }
