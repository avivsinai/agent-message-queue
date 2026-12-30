//go:build !darwin && !linux

package linkipc

import "os"

func OpenBindingsLock() (*os.File, error)    { return nil, errSystem }
func OpenInvitationGuard() (*os.File, error) { return nil, errSystem }
func CheckCompanion() error                  { return errSystem }
