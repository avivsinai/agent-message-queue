package dirwatch

import (
	"fmt"
	"syscall"
)

type directoryFD struct {
	path string
	fd   int
}

type watcherResources []directoryFD

var watchFlagsUdata uint8
var watchFlags uint32 = syscall.NOTE_WRITE | syscall.NOTE_DELETE | syscall.NOTE_RENAME | syscall.NOTE_EXTEND | syscall.NOTE_LINK

func open(paths []string) (*Watcher, error) {
	kq, err := syscall.Kqueue()
	if err != nil {
		return nil, err
	}
	resources := watcherResources{}
	for _, path := range paths {
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			for _, resource := range resources {
				_ = syscall.Close(resource.fd)
			}
			_ = syscall.Close(kq)
			return nil, fmt.Errorf("watch %s: %w", path, err)
		}
		resources = append(resources, directoryFD{path, fd})
		change := syscall.Kevent_t{Ident: uint64(fd), Filter: syscall.EVFILT_VNODE, Flags: syscall.EV_ADD | syscall.EV_ENABLE | syscall.EV_CLEAR | syscall.EV_RECEIPT, Fflags: watchFlags, Udata: &watchFlagsUdata}
		var reply syscall.Kevent_t
		n, registerErr := syscall.Kevent(kq, []syscall.Kevent_t{change}, []syscall.Kevent_t{reply}, nil)
		if registerErr != nil || n != 1 || reply.Flags&syscall.EV_ERROR != 0 {
			for _, resource := range resources {
				_ = syscall.Close(resource.fd)
			}
			_ = syscall.Close(kq)
			return nil, fmt.Errorf("watch %s: %v (event flags %#x)", path, registerErr, reply.Flags)
		}
	}
	w := newWatcher(kq, resources)
	go w.dispatch(w.native)
	return w, nil
}

func (w *Watcher) native() error {
	defer func() {
		for _, resource := range w.resources {
			_ = syscall.Close(resource.fd)
		}
		_ = syscall.Close(w.fd)
	}()
	events := make([]syscall.Kevent_t, 16)
	for {
		n, err := syscall.Kevent(w.fd, nil, events, nil)
		if err != nil {
			if err == syscall.EINTR {
				continue
			}
			select {
			case <-w.closed:
				return nil
			default:
			}
			return fmt.Errorf("directory event: %w", err)
		}
		for _, event := range events[:n] {
			for i, resource := range w.resources {
				if event.Ident != uint64(resource.fd) {
					continue
				}
				path := resource.path
				if event.Flags&syscall.EV_EOF != 0 || event.Fflags&syscall.NOTE_DELETE != 0 || event.Flags&syscall.EV_ERROR != 0 {
					_ = syscall.Close(resource.fd)
					w.resources = append(w.resources[:i], w.resources[i+1:]...)
					w.report(fmt.Errorf("watch lost: %s", path))
				} else if event.Fflags&watchFlags != 0 {
					w.changed(path)
				}
				break
			}
		}
	}
}

func (w *Watcher) stop(int) { _ = syscall.Close(w.fd) }
