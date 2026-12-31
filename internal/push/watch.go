package push

import (
	"context"
	"errors"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/ownerask"
	"github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

type server struct {
	store  *Store
	client *http.Client
	root   string
	cache  ownerask.Cache

	mu                 sync.Mutex
	available, details bool
	waiting            []string
}

type view struct {
	Count   int      `json:"count"`
	Details []string `json:"details,omitempty"`
}

func (s *server) view() (view, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := view{Count: len(s.waiting)}
	if s.details {
		v.Details = s.waiting
	}
	return v, s.available
}

// Only an explicit true in a private user file enables message metadata.
func (s *server) reload() error {
	raw, err := privateRead(s.store.dir, "details", 32)
	value := strings.TrimSpace(string(raw))
	if errors.Is(err, os.ErrNotExist) {
		value = "false"
	} else if err != nil || value != "true" && value != "false" {
		return errors.New("refused push details setting, keeping previous value")
	}
	s.mu.Lock()
	s.details = value == "true"
	s.mu.Unlock()
	return nil
}

func (s *server) scan() (bool, error) {
	d := s.store.snapshot()
	id, err := fsq.StableTreeIdentity(s.root)
	if err != nil || !fsq.SamePersistedTreeIdentity(d.RootID, id) || route.ValidateSessionRoot(s.root) != nil {
		return false, errors.New("base queue unavailable or replaced")
	}
	roots, err := thread.ProjectRoots(s.root)
	if err != nil {
		return false, err
	}
	found := ownerask.Open(roots, time.Now().Add(-thread.DefaultObligationMaxAge), &s.cache)
	if !found.Complete() {
		return false, errors.New("owner request list incomplete")
	}
	pending := map[string]string{}
	var waiting []string
	fresh := false
	for _, ob := range found.Owed {
		if ob.Expired {
			continue
		}
		m := ob.Opener
		if _, known := d.Pending[m.ID]; !known {
			fresh = true
		}
		pending[m.ID] = m.Occurrences[0].Session
		waiting = append(waiting, ob.Requester.Handle+" — "+m.Subject)
	}
	// ProjectRoots omits both archived and inaccessible sessions. Only a
	// missing session directory means removal. A missing agents directory
	// or a dangling link leaves the previous request unresolved.
	scanned := make(map[string]bool, len(roots))
	for _, root := range roots {
		scanned[root.Session] = true
	}
	for key, session := range d.Pending {
		if _, stillPending := pending[key]; stillPending || scanned[session] {
			continue
		}
		if _, err := os.Lstat(filepath.Join(s.root, session)); !errors.Is(err, os.ErrNotExist) {
			return false, errors.New("previously observed session unavailable")
		}
	}
	if d.Pending == nil || !maps.Equal(d.Pending, pending) {
		if err := s.store.record(pending); err != nil {
			return false, err
		}
	}
	s.mu.Lock()
	s.waiting = waiting
	s.mu.Unlock()
	return fresh, nil
}

// Persist the full set before dispatch. A restart cannot replay a notice
// and a long queue cannot evict a request that still waits.
func (s *Store) record(pending map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.data
	next.Pending = pending
	return s.commit(next)
}

func (s *server) poll(ctx context.Context) error {
	fresh, err := s.scan()
	s.mu.Lock()
	s.available = err == nil
	s.mu.Unlock()
	if err == nil && fresh {
		return s.store.notify(ctx, s.client, true)
	}
	return err
}

func (s *server) watch(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var refused, failed bool
	for {
		err := s.reload()
		if err != nil && !refused {
			log.Print(err)
		}
		refused = err != nil
		err = s.poll(ctx)
		if err != nil && !failed {
			log.Print(err)
		}
		failed = err != nil
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
