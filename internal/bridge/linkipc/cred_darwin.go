package linkipc

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func peerUID(fd int) (int, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, err
	}
	if cred.Version != 0 { // XUCRED_VERSION
		return 0, fmt.Errorf("peer credential version %d", cred.Version)
	}
	return int(cred.Uid), nil
}
