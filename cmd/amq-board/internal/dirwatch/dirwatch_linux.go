package dirwatch

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

const directoryOpenMode = unix.O_PATH

const (
	inotifyChanges = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO
	inotifyLoss    = unix.IN_DELETE_SELF | unix.IN_MOVE_SELF | unix.IN_UNMOUNT | unix.IN_IGNORED
)

type nativeWatch struct {
	fd   int
	poll [2]unix.PollFd
	buf  [64 * 1024]byte
}

func newNativeWatch(stop int) (*nativeWatch, error) {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		return nil, fmt.Errorf("open directory inotify: %w", err)
	}
	return &nativeWatch{fd: fd, poll: [2]unix.PollFd{
		{Fd: int32(fd), Events: unix.POLLIN},
		{Fd: int32(stop), Events: unix.POLLIN},
	}}, nil
}

// add takes ownership of fd. The proc descriptor path attaches inotify to the
// directory already opened with O_NOFOLLOW, even if its name is replaced.
func (n *nativeWatch) add(fd int) (int, error) {
	key, err := unix.InotifyAddWatch(n.fd, "/proc/self/fd/"+strconv.Itoa(fd), inotifyChanges|inotifyLoss|unix.IN_ONLYDIR)
	if closeErr := unix.Close(fd); closeErr != nil {
		err = errors.Join(err, closeErr)
	}
	return key, err
}

func (n *nativeWatch) wait(events map[int]bool, timeout time.Duration) (bool, error) {
	milliseconds := int((max(0, timeout) + time.Millisecond - 1) / time.Millisecond)
	count, err := unix.Poll(n.poll[:], milliseconds)
	if errors.Is(err, unix.EINTR) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("poll directory inotify: %w", err)
	}
	if count == 0 {
		return false, nil
	}
	stopped := n.poll[1].Revents&unix.POLLHUP != 0
	if n.poll[1].Revents&^unix.POLLHUP != 0 || n.poll[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
		return false, errors.New("directory inotify poll lost its descriptor")
	}
	if n.poll[0].Revents&unix.POLLIN == 0 {
		return stopped, nil
	}
	size, err := unix.Read(n.fd, n.buf[:])
	if errors.Is(err, unix.EINTR) {
		return false, nil
	}
	if errors.Is(err, unix.EAGAIN) {
		return stopped, nil
	}
	if err != nil {
		return false, fmt.Errorf("read directory inotify: %w", err)
	}
	if size == 0 {
		return false, errors.New("directory inotify stream closed")
	}
	return stopped, decodeInotifyEvents(events, n.buf[:size])
}

func decodeInotifyEvents(events map[int]bool, data []byte) error {
	for len(data) != 0 {
		if len(data) < unix.SizeofInotifyEvent {
			return errors.New("short directory inotify event")
		}
		key := int(int32(binary.NativeEndian.Uint32(data[:4])))
		mask := binary.NativeEndian.Uint32(data[4:8])
		nameSize := binary.NativeEndian.Uint32(data[12:16])
		if nameSize > uint32(len(data)-unix.SizeofInotifyEvent) {
			return errors.New("short directory inotify event name")
		}
		if mask&unix.IN_Q_OVERFLOW != 0 {
			return ErrOverflow
		}
		if mask&(inotifyChanges|inotifyLoss) != 0 {
			events[key] = events[key] || mask&inotifyLoss != 0
		}
		data = data[unix.SizeofInotifyEvent+int(nameSize):]
	}
	return nil
}

func (n *nativeWatch) remove(key int) error {
	_, err := unix.InotifyRmWatch(n.fd, uint32(key))
	if errors.Is(err, unix.EINVAL) {
		// A self-delete or unmount can have removed the watch already.
		return nil
	}
	return err
}

func (n *nativeWatch) close(map[int][]directory) error { return unix.Close(n.fd) }
