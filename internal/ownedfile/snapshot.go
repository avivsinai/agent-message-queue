// Package ownedfile reads user-owned configuration through pinned directory descriptors.
package ownedfile

// SnapshotReadChangedError marks an observation that could not bind one
// stable file identity. It is retryable only when the caller can restart the
// complete read-only decision without reusing evidence from the failed read.
type SnapshotReadChangedError struct {
	err error
}

func (err *SnapshotReadChangedError) Error() string {
	return err.err.Error()
}

func (err *SnapshotReadChangedError) Unwrap() error {
	return err.err
}

// NewSnapshotReadChangedError wraps err; it returns nil for a nil err.
func NewSnapshotReadChangedError(err error) error {
	if err == nil {
		return nil
	}
	return &SnapshotReadChangedError{err: err}
}
