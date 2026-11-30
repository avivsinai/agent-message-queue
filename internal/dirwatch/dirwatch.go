// Package dirwatch reports a change in an exact directory. It deliberately
// gives the caller no message or filename interpretation.
package dirwatch

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"syscall"
)

// Watcher owns only directory descriptors and one OS notification descriptor.
type Watcher struct {
	fd        int
	Events    chan string
	Errors    chan error
	closed    chan struct{}
	done      chan struct{}
	changes   chan string
	errors    chan error
	resources watcherResources
}

// Open watches exact, existing, non-symlink directories. An incomplete
// initialization is an error and leaves no descriptor behind.
func Open(directories []string) (*Watcher, error) {
	paths := make([]string, 0, len(directories))
	seen := map[string]bool{}
	for _, dir := range directories {
		dir = filepath.Clean(dir)
		if seen[dir] {
			continue
		}
		seen[dir] = true
		info, err := os.Lstat(dir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("not an ordinary directory: " + dir)
		}
		paths = append(paths, dir)
	}
	sort.Strings(paths)
	return open(paths)
}

func newWatcher(fd int, resources watcherResources) *Watcher {
	return &Watcher{fd: fd, Events: make(chan string), Errors: make(chan error), closed: make(chan struct{}), done: make(chan struct{}), changes: make(chan string, 1024), errors: make(chan error, 1), resources: resources}
}

func (w *Watcher) report(err error) bool {
	w.errors <- err
	return true
}

func (w *Watcher) changed(dir string) bool {
	select {
	case w.changes <- dir:
	case <-w.closed:
	default:
		// A full path buffer tells the caller to rebuild. No event stream
		// can imply that an unlisted path is unchanged.
		select {
		case w.errors <- errors.New("directory changes exceeded the dispatch bound"):
		default:
		}
	}
	return true
}

func (w *Watcher) dispatch(next func() error) {
	defer close(w.done)
	defer close(w.Events)
	defer close(w.Errors)
	pending := map[string]bool{}
	var path string
	var event chan string
	exit := make(chan error, 1)
	go func() {
		err := next()
		if errors.Is(err, syscall.EBADF) || errors.Is(err, os.ErrClosed) {
			select {
			case <-w.closed:
				err = nil
			default:
				err = errors.New("directory watch lost")
			}
		}
		exit <- err
	}()
	for {
		select {
		case dir := <-w.changes:
			pending[dir] = true
		case err := <-w.errors:
			select {
			case w.Errors <- err:
			case <-w.closed:
				return
			}
		case event <- path:
			delete(pending, path)
			path = ""
		case err := <-exit:
			if err != nil {
				select {
				case w.Errors <- err:
				case <-w.closed:
				}
			}
			return
		case <-w.closed:
			return
		}
		if path == "" {
			for dir := range pending {
				path, event = dir, w.Events
				break
			}
		}
		if path == "" {
			event = nil
		}
	}
}

// Close is idempotent. It ends both event channels after the OS loop exits.
func (w *Watcher) Close() error {
	select {
	case <-w.closed:
	default:
		close(w.closed)
	}
	w.stop(w.fd)
	<-w.done
	return nil
}
