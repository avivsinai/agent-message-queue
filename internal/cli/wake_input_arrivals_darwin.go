//go:build darwin

package cli

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// recordInputArrival ignores the wake's own doorbell. Only one- and
// two-byte user arrivals start a draft hold.
func (g *wakeInputGuard) recordInputArrival(count int, now time.Time) {
	if g.consumeOwnArrival(count, now) || g.ownWrite.Load() {
		return
	}
	if count >= 1 && count <= 2 {
		g.lastKeyAt.Store(now.UnixNano())
	}
}

func (g *wakeInputGuard) consumeOwnArrival(count int, now time.Time) bool {
	if until := g.ownBytesUntil.Load(); until != 0 {
		if now.After(time.Unix(0, until)) {
			g.ownBytes.Store(0)
		}
	}
	for {
		remaining := g.ownBytes.Load()
		if remaining == 0 {
			return false
		}
		left := max(remaining-int64(count), int64(0))
		if g.ownBytes.CompareAndSwap(remaining, left) {
			return true
		}
	}
}

func (g *wakeInputGuard) startDraftSensor(tty string) {
	if err := startWakeInputArrivals(g, tty); err != nil {
		g.draftSensorOff.Store(true)
	} else {
		g.draftSensor.Store(true)
	}
}

// startWakeInputArrivals watches a second descriptor of the same tty. It
// never reads bytes and closes that descriptor on every exit.
func startWakeInputArrivals(g *wakeInputGuard, tty string) error {
	fd, err := unix.Open(tty, unix.O_RDONLY|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	stdinInfo, err := os.Stdin.Stat()
	if err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	targetInfo, err := os.Stat(tty)
	if err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	if !os.SameFile(stdinInfo, targetInfo) {
		return errors.Join(fmt.Errorf("arrival sensor tty does not match stdin"), unix.Close(fd))
	}
	queue, err := unix.Kqueue()
	if err != nil {
		return errors.Join(err, unix.Close(fd))
	}
	unix.CloseOnExec(queue)
	cancel := make([]int, 2)
	if err := unix.Pipe(cancel); err != nil {
		return errors.Join(err, unix.Close(queue), unix.Close(fd))
	}
	unix.CloseOnExec(cancel[0])
	unix.CloseOnExec(cancel[1])
	changes := []unix.Kevent_t{
		{Ident: uint64(fd), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_ENABLE | unix.EV_CLEAR},
		{Ident: uint64(cancel[0]), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_ENABLE},
	}
	if _, err := unix.Kevent(queue, changes, nil, nil); err != nil {
		return errors.Join(err, unix.Close(queue), unix.Close(cancel[0]), unix.Close(cancel[1]), unix.Close(fd))
	}
	done := make(chan struct{})
	go watchWakeInputArrivals(g, queue, fd, cancel, done)
	var once sync.Once
	var stopErr error
	g.stopArrivals = func() error {
		once.Do(func() {
			// Only this closure writes and closes cancel[1]. The watcher can
			// stop first without making this descriptor number reusable.
			select {
			case <-done:
			default:
				for {
					_, stopErr = unix.Write(cancel[1], []byte{1})
					if !errors.Is(stopErr, syscall.EINTR) {
						break
					}
				}
			}
			<-done
			stopErr = errors.Join(stopErr, unix.Close(cancel[1]))
			if errors.Is(stopErr, syscall.EBADF) || errors.Is(stopErr, syscall.EPIPE) {
				stopErr = nil
			}
		})
		return stopErr
	}
	return nil
}

func watchWakeInputArrivals(g *wakeInputGuard, queue, watchFD int, cancel []int, done chan<- struct{}) {
	// Keep the blocking kevent wait on one stable OS-thread owner.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)
	defer g.draftSensor.Store(false)
	defer g.draftSensorOff.Store(true)
	defer func() {
		_ = unix.Close(queue)
		_ = unix.Close(cancel[0])
		_ = unix.Close(watchFD)
	}()
	for {
		events := make([]unix.Kevent_t, 2)
		count, err := unix.Kevent(queue, nil, events, nil)
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		for _, event := range events[:count] {
			if event.Filter != unix.EVFILT_READ {
				continue
			}
			if int(event.Ident) == cancel[0] {
				return
			}
			if int(event.Ident) != watchFD {
				continue
			}
			if event.Flags&unix.EV_EOF != 0 {
				return
			}
			g.recordInputArrival(int(event.Data), time.Now())
		}
	}
}
