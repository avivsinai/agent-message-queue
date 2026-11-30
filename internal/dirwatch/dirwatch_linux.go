package dirwatch

import (
	"fmt"

	"github.com/fsnotify/fsnotify"
)

type watcherResources struct{ native *fsnotify.Watcher }

func open(paths []string) (*Watcher, error) {
	native, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := newWatcher(0, watcherResources{native: native})
	for _, path := range paths {
		if err := native.Add(path); err != nil {
			_ = native.Close()
			return nil, fmt.Errorf("watch %s: %w", path, err)
		}
	}
	go w.dispatch(w.native)
	return w, nil
}

func (w *Watcher) native() error {
	for {
		select {
		case <-w.closed:
			return nil
		case event, ok := <-w.resources.native.Events:
			if !ok {
				select {
				case <-w.closed:
					return nil
				default:
				}
				return fmt.Errorf("directory event stream closed")
			}
			w.changed(event.Name)
		case err, ok := <-w.resources.native.Errors:
			if !ok {
				select {
				case <-w.closed:
					return nil
				default:
				}
				return fmt.Errorf("directory error stream closed")
			}
			w.report(err)
			if err == fsnotify.ErrEventOverflow {
				return nil
			}
		}
	}
}

func (w *Watcher) stop(int) { _ = w.resources.native.Close() }
