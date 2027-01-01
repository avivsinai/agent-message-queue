//go:build darwin

package cli

import (
	"errors"
	"runtime"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// startWakeInputArrivals watches readable tty events without consuming input.
// The caller keeps stdin open for the life of the returned watcher.
func startWakeInputArrivals(g *wakeInputGuard, stdin int) error {
	queue, err := unix.Kqueue()
	if err != nil {
		return err
	}
	unix.CloseOnExec(queue)
	cancel := make([]int, 2)
	if err := unix.Pipe(cancel); err != nil {
		return errors.Join(err, unix.Close(queue))
	}
	unix.CloseOnExec(cancel[0])
	unix.CloseOnExec(cancel[1])
	changes := []unix.Kevent_t{
		{Ident: uint64(stdin), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_ENABLE | unix.EV_CLEAR},
		{Ident: uint64(cancel[0]), Filter: unix.EVFILT_READ, Flags: unix.EV_ADD | unix.EV_ENABLE},
	}
	if _, err := unix.Kevent(queue, changes, nil, nil); err != nil {
		return errors.Join(err, unix.Close(queue), unix.Close(cancel[0]), unix.Close(cancel[1]))
	}
	done := make(chan struct{})
	go watchWakeInputArrivals(g, queue, stdin, cancel, done)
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
		})
		return stopErr
	}
	return nil
}

func watchWakeInputArrivals(g *wakeInputGuard, queue, stdin int, cancel []int, done chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)
	defer func() {
		_ = unix.Close(queue)
		_ = unix.Close(cancel[0])
		_ = unix.Close(cancel[1])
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
			if int(event.Ident) != stdin {
				continue
			}
			arrival := int(event.Data) - lastCount
			if int(event.Data) < lastCount {
				arrival = int(event.Data)
			}
			lastCount = int(event.Data)
			if g.consumeOwnArrival(arrival) || g.ownWrite.Load() {
				lastCount = 0
				continue
			}
			if arrival >= 1 && arrival <= 2 || arrival >= 32 {
				g.lastKeyAt.Store(time.Now().UnixNano())
			}
		}
		// A fast reader drains between kqueue returns. Give it one scheduling
		// turn, then reset the total. A slow reader keeps the rise as the size.
		time.Sleep(5 * time.Millisecond)
		if pending, err := unix.IoctlGetInt(stdin, ttyInputQueueRequest); err == nil && pending == 0 {
			lastCount = 0
		}
	}
}
