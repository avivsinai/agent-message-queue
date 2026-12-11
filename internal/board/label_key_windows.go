//go:build windows

package board

import "os"

// Windows uses the creating user's ACL; Unix permission bits do not describe it.
func validBoardLabelKeyMode(os.FileMode) bool { return true }

func validBoardLabelKeyParentMode(os.FileMode) bool { return true }
