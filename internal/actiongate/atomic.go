package actiongate

import (
	"bytes"
	"fmt"
	"io"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// writeStateAtomic uses the root's owned tmp/rename/sync helper, then reads
// the installed private file back through the no-follow root capability. A
// non-empty returned path with an error means the rename committed but a
// subsequent durability or validation step failed; callers must not allow a
// command on that uncertain state.
func writeStateAtomic(root *fsq.DeliveryRoot, name string, data []byte) (string, error) {
	path, err := root.WriteFileAtomic("extensions/actiongate", "state.json", data, 0o600)
	if err != nil {
		return path, err
	}
	installed, _, err := root.OpenRegularNoFollow(name)
	if err != nil {
		return path, err
	}
	defer func() { _ = installed.Close() }()
	info, err := installed.Stat()
	if err != nil {
		return path, err
	}
	if info.Size() != int64(len(data)) || info.Mode().Perm() != 0o600 || !info.Mode().IsRegular() {
		return path, fmt.Errorf("installed approval state failed validation")
	}
	actual, err := io.ReadAll(io.LimitReader(installed, int64(len(data))+1))
	if err != nil {
		return path, err
	}
	if !bytes.Equal(actual, data) {
		return path, fmt.Errorf("installed approval state differs from its validated contents")
	}
	return path, nil
}
