// Package dirwatch reports that a directory changed, without file names.
//
// On macOS and Linux, Open refuses a symlink in the final path component and
// binds each path to its inode. The running watch rechecks each path every 30
// seconds. ErrOverflow reports a full change queue, or a kernel queue overflow
// on Linux. Other platforms return errors.ErrUnsupported.
//
// The board and amq owner watch watch queue directories that can hold many files. On macOS this
// package holds one descriptor per directory plus three; fsnotify also opens
// one per child entry. Linux holds three descriptors in total. One
// implementation serves both platforms. amq-bridge uses fsnotify because it
// needs the names of changed files.
package dirwatch

import (
	"errors"
	"os"
	"sync"
)

// ErrOverflow reports that queued directory changes were lost. The watcher
// stops; the consumer must reopen a validated directory set and reconcile.
var ErrOverflow = errors.New("directory watch overflow")

// Watch reports changes and failures for the directories passed to Open.
type Watch struct {
	changed chan string
	errs    chan error
	done    chan struct{}

	stopWriter *os.File
	stopOnce   sync.Once
	stopErr    error
	closeErr   error
}

// Changed reports a directory using its spelling from Open. Several changes
// can be reported together as one notification.
func (w *Watch) Changed() <-chan string { return w.changed }

// Errors reports watch loss and overflow. After a directory's loss is reported,
// changes for that directory will no longer be queued. An overflow stops the watch.
func (w *Watch) Errors() <-chan error { return w.errs }

// Close stops watching, waits for native cleanup, and closes both streams.
// Buffered changes and errors can still be read after Close returns.
// It is safe to call concurrently, including while notifications are pending.
func (w *Watch) Close() error {
	if w.done == nil {
		return nil
	}
	w.requestStop()
	<-w.done
	return errors.Join(w.stopErr, w.closeErr)
}

func (w *Watch) requestStop() {
	w.stopOnce.Do(func() {
		w.stopErr = w.stopWriter.Close()
	})
}
