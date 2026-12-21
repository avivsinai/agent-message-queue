//go:build windows

package fsq

import "errors"

var errStateBatchBarrierUnsupported = errors.New("directory sync unsupported")

func isStateBatchBarrierUnsupported(err error) bool {
	return errors.Is(err, errStateBatchBarrierUnsupported) || isDirSyncUnsupported(err)
}
