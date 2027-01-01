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

// startWakeInputArrivals watches stdin and owns a second descriptor of the
// same tty. It never reads bytes and closes that descriptor on every exit.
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
	watchFD := int(os.Stdin.Fd())
	changes := []unix.Kevent_t{
		{Ident: uint64(watchFD), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_ENABLE | unix.EV_CLEAR},
		{Ident: uint64(cancel[0]), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_ENABLE},
	}
	if _, err := unix.Kevent(queue, changes, nil, nil); err != nil {
		return errors.Join(err, unix.Close(queue), unix.Close(cancel[0]), unix.Close(cancel[1]), unix.Close(fd))
	}
	done := make(chan struct{})
	go watchWakeInputArrivals(g, queue, watchFD, fd, cancel, done)
	var once sync.Once
	var stopErr error
	g.stopArrivals = func() error {
		once.Do(func() {
			for {
				_, stopErr = unix.Write(cancel[1], []byte{1})
				if !errors.Is(stopErr, syscall.EINTR) {
					break
				}
			}
			<-done
			if errors.Is(stopErr, syscall.EBADF) || errors.Is(stopErr, syscall.EPIPE) {
				stopErr = nil
			}
		})
		return stopErr
	}
	return nil
}

func watchWakeInputArrivals(g *wakeInputGuard, queue, watchFD, ownedFD int, cancel []int, done chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)
	defer g.draftSensor.Store(false)
	defer g.draftSensorOff.Store(true)
	defer func() {
		_ = unix.Close(queue)
		_ = unix.Close(cancel[0])
		_ = unix.Close(cancel[1])
		_ = unix.Close(ownedFD)
	}()
	lastCount := 0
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
			arrival := int(event.Data) - lastCount
			if int(event.Data) < lastCount {
				arrival = int(event.Data)
			}
			lastCount = int(event.Data)
			if g.recordInputArrival(arrival, time.Now()) {
				lastCount = 0
			}
		}
		// A fast reader drains between kqueue returns. Give it one scheduling
		// turn, then reset the total. A slow reader keeps the rise as the size.
		time.Sleep(5 * time.Millisecond)
		if pending, err := unix.IoctlGetInt(watchFD, ttyInputQueueRequest); err == nil && pending == 0 {
			lastCount = 0
		}
	}
}
