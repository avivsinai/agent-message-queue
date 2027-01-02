package push

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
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

	logged string // the last gaps in the log, used only by the watch loop

	mu                          sync.Mutex
	available, partial, details bool
	count, followed             int
	waiting, results            []string
}

type view struct {
	Count           int      `json:"count"`
	Followed        int      `json:"followed,omitempty"`
	Partial         bool     `json:"partial,omitempty"` // more may wait than Count
	Details         []string `json:"details,omitempty"`
	FollowedDetails []string `json:"followed_details,omitempty"`
}

func (s *server) view() (view, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := view{Count: s.count, Followed: s.followed, Partial: s.partial}
	if s.details {
		v.Details = s.waiting
		v.FollowedDetails = s.results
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

// scan records the requests that wait and reports whether one is new. A list
// with gaps still counts: it adds what it found, and keeps a known request
// that it may have missed.
func (s *server) scan() (bool, error) {
	d := s.store.snapshot()
	unavailable := func(cause string) (bool, error) {
		if cause != d.Problem {
			if err := s.store.record(d.Pending, d.Followed, cause, nil); err != nil {
				return false, err
			}
		}
		return false, errors.New(cause)
	}
	id, err := fsq.StableTreeIdentity(s.root)
	if err != nil || !fsq.SamePersistedTreeIdentity(d.RootID, id) || route.ValidateSessionRoot(s.root) != nil {
		return unavailable("base queue unavailable or replaced")
	}
	roots, err := thread.ProjectRoots(s.root)
	if err != nil {
		return unavailable("base queue cannot be listed")
	}
	cutoff := time.Now().Add(-thread.DefaultObligationMaxAge)
	found := ownerask.Open(roots, cutoff, &s.cache)
	// ProjectRoots omits both archived and inaccessible sessions. Only a
	// missing session directory means removal. A missing agents directory
	// or a dangling link is a session that was not read.
	rootOf := make(map[string]string, len(roots))
	for _, root := range roots {
		rootOf[root.Session] = root.Root
	}
	var additionalSkipped []thread.Skipped
	for _, held := range d.Pending {
		for _, session := range held {
			path := filepath.Join(s.root, session)
			if _, listed := rootOf[session]; listed {
				continue
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				rootOf[session] = path
				additionalSkipped = append(additionalSkipped, thread.Skipped{Path: path})
			}
		}
	}
	found = found.WithAdditionalSkipped(additionalSkipped)
	unread := func(session string) bool {
		return slices.ContainsFunc(found.Skipped, func(sk thread.Skipped) bool { return ownerask.NotRead(sk, rootOf[session]) })
	}
	pending := map[string]sessions{}
	judged := map[string]bool{}
	var waiting []string
	for _, ob := range found.Owner {
		m := ob.Opener
		judged[m.ID] = true
		if ob.Closed || ob.Expired {
			continue
		}
		// A session that was not read in full may still hold its copy.
		held := slices.DeleteFunc(slices.Clone(d.Pending[m.ID]), func(session string) bool { return !unread(session) })
		for _, copied := range m.Occurrences {
			held = append(held, copied.Session)
		}
		slices.Sort(held)
		pending[m.ID] = slices.Compact(held)
		waiting = append(waiting, ob.Requester.Handle+" — "+m.Subject)
	}
	for id, held := range d.Pending {
		var paths []string
		for _, session := range held {
			paths = append(paths, rootOf[session])
		}
		created, dated := format.IDTime(id)
		if !judged[id] && (!dated || created.After(cutoff)) && ownerask.Missed(found.Skipped, found.Unresolved, id, paths...) {
			pending[id] = held
		}
	}
	fresh := make(map[string]bool)
	for id := range pending {
		if _, known := d.Pending[id]; !known {
			fresh[id] = true
		}
	}
	problem := gaps(found)
	previous := make([]thread.Follow, 0, len(d.Followed))
	for id := range d.Followed {
		previous = append(previous, thread.Follow{Record: thread.Entry{ID: id}})
	}
	followedResults := ownerask.RetainedFollowResults(found.Follows, previous, found.Skipped)
	followed := make(map[string]bool, len(followedResults))
	for _, follow := range followedResults {
		id := follow.Record.ID
		followed[id] = true
		if !d.Followed[id] {
			fresh[id] = true
		}
	}
	var results []string
	for _, follow := range followedResults {
		if follow.Result != nil {
			results = append(results, follow.Result.From+" — "+follow.Result.Subject)
		}
	}
	if d.Pending == nil || problem != d.Problem || !maps.EqualFunc(d.Pending, pending, slices.Equal[sessions]) || !maps.Equal(d.Followed, followed) {
		if err := s.store.record(pending, followed, problem, fresh); err != nil {
			return false, err
		}
	}
	if problem != s.logged {
		log.Print(cmp.Or(problem, "owner request list complete again"))
		s.logged = problem
	}
	s.mu.Lock()
	s.waiting, s.results = waiting, results
	s.count, s.followed, s.partial = len(pending), len(followed), problem != ""
	s.mu.Unlock()
	return len(fresh) > 0, nil
}

// gaps says why a list may miss a request, in counts only: a path, an id or
// a subject can be private. It is empty for a complete list.
func gaps(found ownerask.Result) string {
	if found.Complete() {
		return ""
	}
	lineage := 0
	for _, un := range found.Unresolved {
		if !(ownerask.Result{Unresolved: []thread.Unresolved{un}}).Complete() {
			lineage++
		}
	}
	var parts []string
	for _, gap := range []struct {
		what  string
		count int
	}{
		{"files, folders or sessions not read", len(found.Skipped)},
		{"messages without a readable earlier message", lineage},
		{"answers that fit no single request", len(found.Ambiguous)},
	} {
		if gap.count > 0 {
			parts = append(parts, fmt.Sprintf("%s: %d", gap.what, gap.count))
		}
	}
	return "owner request list has gaps (" + strings.Join(parts, ", ") + "); amq owner list --json names them"
}

func (s *server) startPoll(ctx context.Context, sends *sync.WaitGroup, report func(error)) error {
	_, err := s.scan()
	s.mu.Lock()
	s.available = err == nil
	s.mu.Unlock()
	if err != nil {
		return err
	}
	due, err := s.store.claim(time.Now())
	if err != nil {
		return err
	}
	for _, endpoint := range due {
		sends.Go(func() {
			gone, err := s.store.send(ctx, s.client, endpoint)
			if err := s.store.settle(endpoint, gone, ctx.Err() != nil, err); err != nil {
				report(browserError(endpoint, err))
			}
		})
	}
	return nil
}

func (s *server) watch(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var sends sync.WaitGroup
	defer sends.Wait() // finish writing results before Serve releases its lock
	var refused bool
	var last string
	for {
		err := s.reload()
		if err != nil && !refused {
			log.Print(err)
		}
		refused = err != nil
		text := ""
		if err := s.startPoll(ctx, &sends, func(err error) { log.Print(err) }); err != nil {
			text = err.Error()
		}
		if text != "" && text != last {
			log.Print(text)
		}
		last = text
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
