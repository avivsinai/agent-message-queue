//go:build darwin || linux

package dirwatch

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	eventBufferSize = 256
	// Moving an ancestor can change a pathname without changing the watched inode.
	identityCheckInterval = 30 * time.Second
)

type identity struct {
	device uint64
	inode  uint64
}

func identityOf(stat unix.Stat_t) identity {
	return identity{device: uint64(stat.Dev), inode: uint64(stat.Ino)}
}

type directory struct {
	name     string
	path     string
	identity identity
}

func (d directory) verify() error {
	var stat unix.Stat_t
	if err := unix.Lstat(d.path, &stat); err != nil {
		return err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR || identityOf(stat) != d.identity {
		return errors.New("path no longer names the watched directory")
	}
	return nil
}

type unixWatch struct {
	*Watch
	native      *nativeWatch
	stopReader  *os.File
	directories map[int][]directory
}

// Open watches existing directories. A symlink in the final component is
// refused, including when the input has trailing slashes.
func Open(dirs []string) (_ *Watch, err error) {
	stopReader, stopWriter, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("open directory watch stop pipe: %w", err)
	}
	native, err := newNativeWatch(int(stopReader.Fd()))
	if err != nil {
		return nil, errors.Join(err, stopReader.Close(), stopWriter.Close())
	}
	w := &unixWatch{
		Watch: &Watch{
			changed:    make(chan string, eventBufferSize),
			errs:       make(chan error, len(dirs)+1),
			done:       make(chan struct{}),
			stopWriter: stopWriter,
		},
		native:      native,
		stopReader:  stopReader,
		directories: make(map[int][]directory),
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, w.closeNative(), stopWriter.Close())
		}
	}()
	if err := w.register(dirs); err != nil {
		return nil, err
	}
	go w.run()
	return w.Watch, nil
}

func (w *unixWatch) register(dirs []string) error {
	seen := make(map[string]bool)
	registered := make(map[identity]int)
	var cwd string
	for _, name := range dirs {
		if seen[name] {
			continue
		}
		seen[name] = true
		if name == "" {
			return errors.New("watch directory: empty path")
		}
		path := strings.TrimRight(name, "/")
		if path == "" {
			path = "/"
		}
		if path[0] != '/' {
			if cwd == "" {
				var err error
				cwd, err = os.Getwd()
				if err != nil {
					return fmt.Errorf("resolve relative watch path %q: %w", name, err)
				}
			}
			// Keep '..' intact because traversing a symlink earlier in the
			// path can change its meaning.
			path = cwd + "/" + path
		}
		if err := w.registerDirectory(name, path, registered); err != nil {
			return fmt.Errorf("watch directory %q: %w", name, err)
		}
	}
	return nil
}

func (w *unixWatch) registerDirectory(name, path string, registered map[identity]int) error {
	fd, err := unix.Open(path, directoryOpenMode|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	d := directory{name: name, path: path, identity: identityOf(stat)}
	key, exists := registered[d.identity]
	if exists {
		if err := unix.Close(fd); err != nil {
			return err
		}
	} else {
		key, err = w.native.add(fd)
		if err != nil {
			return err
		}
		registered[d.identity] = key
	}
	w.directories[key] = append(w.directories[key], d)
	return d.verify()
}

func (w *unixWatch) closeNative() error {
	return errors.Join(w.native.close(w.directories), w.stopReader.Close())
}

func (w *unixWatch) run() {
	err := w.watch()
	w.requestStop()
	w.closeErr = w.closeNative()
	if err != nil {
		w.errs <- err
	}
	close(w.changed)
	close(w.errs)
	close(w.done)
}

func (w *unixWatch) watch() error {
	checkAt := time.Now().Add(identityCheckInterval)
	events := make(map[int]bool)
	for len(w.directories) != 0 {
		clear(events)
		stopped, err := w.native.wait(events, time.Until(checkAt))
		if err != nil {
			return err
		}
		for key, lost := range events {
			if err := w.update(key, true, lost); err != nil {
				return err
			}
		}
		// Dispatch the final batch even if it also carried the stop signal.
		if stopped {
			return nil
		}
		if !time.Now().Before(checkAt) {
			for key := range w.directories {
				if err := w.update(key, false, false); err != nil {
					return err
				}
			}
			checkAt = time.Now().Add(identityCheckInterval)
		}
	}
	return nil
}

func (w *unixWatch) update(key int, changed, lost bool) error {
	dirs := w.directories[key]
	if len(dirs) == 0 {
		return nil
	}
	remaining := dirs[:0]
	var failures []error
	for _, d := range dirs {
		err := d.verify()
		if lost && err == nil {
			err = errors.New("native watch was invalidated")
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("watch lost for %q: %w", d.name, err))
			continue
		}
		remaining = append(remaining, d)
	}
	if len(remaining) == 0 {
		delete(w.directories, key)
		if err := w.native.remove(key); err != nil {
			failures = append(failures, fmt.Errorf("remove lost directory watch: %w", err))
			return errors.Join(failures...)
		}
	} else {
		w.directories[key] = remaining
	}
	// There is room for one loss per supplied path plus one terminal error,
	// even when the recipient is not listening yet.
	for _, err := range failures {
		w.errs <- err
	}
	if changed {
		for _, d := range remaining {
			select {
			case w.changed <- d.name:
			default:
				return errOverflow
			}
		}
	}
	return nil
}
