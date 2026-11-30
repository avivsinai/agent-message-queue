package dirwatch

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

const directoryOpenMode = unix.O_RDONLY

const vnodeLoss = unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE

type nativeWatch struct {
	queue  int
	stop   int
	events [64]unix.Kevent_t
}

func newNativeWatch(stop int) (*nativeWatch, error) {
	queue, err := unix.Kqueue()
	if err != nil {
		return nil, fmt.Errorf("open directory kqueue: %w", err)
	}
	unix.CloseOnExec(queue)
	change := unix.Kevent_t{Ident: uint64(stop), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD}
	if _, err := unix.Kevent(queue, []unix.Kevent_t{change}, nil, nil); err != nil {
		return nil, errors.Join(fmt.Errorf("register directory watch stop pipe: %w", err), unix.Close(queue))
	}
	return &nativeWatch{queue: queue, stop: stop}, nil
}

// add takes ownership of fd, including if registration fails.
func (n *nativeWatch) add(fd int) (int, error) {
	change := unix.Kevent_t{
		Ident:  uint64(fd),
		Filter: unix.EVFILT_VNODE,
		Flags:  unix.EV_ADD | unix.EV_CLEAR,
		Fflags: unix.NOTE_WRITE | unix.NOTE_EXTEND | unix.NOTE_LINK | vnodeLoss,
	}
	if _, err := unix.Kevent(n.queue, []unix.Kevent_t{change}, nil, nil); err != nil {
		return 0, errors.Join(err, unix.Close(fd))
	}
	return fd, nil
}

func (n *nativeWatch) wait(events map[int]bool, timeout time.Duration) (bool, error) {
	wait := unix.NsecToTimespec(max(0, timeout).Nanoseconds())
	count, err := unix.Kevent(n.queue, nil, n.events[:], &wait)
	if errors.Is(err, unix.EINTR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read directory kqueue: %w", err)
	}
	stopped := false
	for _, event := range n.events[:count] {
		key := int(event.Ident)
		if event.Filter == unix.EVFILT_READ && key == n.stop {
			stopped = true
		}
		if event.Filter == unix.EVFILT_VNODE {
			lost := event.Flags&(unix.EV_EOF|unix.EV_ERROR) != 0 || event.Fflags&vnodeLoss != 0
			events[key] = events[key] || lost
		}
	}
	return stopped, nil
}

func (n *nativeWatch) remove(key int) error { return unix.Close(key) }

func (n *nativeWatch) close(dirs map[int][]directory) error {
	var err error
	for fd := range dirs {
		err = errors.Join(err, unix.Close(fd))
	}
	return errors.Join(err, unix.Close(n.queue))
}
