package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/link"
	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/inventory"
)

// Each physical queue has one socket per service. The request carries only an opaque
// local binding and can never choose a path, session or command.
type linkServices struct {
	p         *link.Provider
	dialer    *upDialScheduler
	ctx       context.Context
	cancel    context.CancelFunc
	listeners []*linkipc.Listener
	slots     chan struct{}
	failed    chan error
	workers   sync.WaitGroup
	once      sync.Once
	ready     atomic.Bool
	lastIssue string
}

func listenLink(ctx context.Context, p *link.Provider, dialer *upDialScheduler) (*linkServices, error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &linkServices{p: p, dialer: dialer, ctx: ctx, cancel: cancel, slots: make(chan struct{}, 32), failed: make(chan error, 1)}
	s.checkCompanion()
	for _, service := range []linkipc.Service{linkipc.Mail, linkipc.Who} {
		l, err := linkipc.ListenService(service, p.ID)
		if err != nil {
			s.close()
			return nil, fmt.Errorf("listen for %s: %w", service, err)
		}
		s.listeners = append(s.listeners, l)
		s.workers.Go(func() { s.serve(service, l) })
	}
	return s, nil
}

// The watch loop owns the diagnostic. It keeps both service sockets while
// the companion is down so a second courier cannot take over during an upgrade.
func (s *linkServices) checkCompanion() {
	err := link.CheckReady(version)
	s.ready.Store(err == nil)
	if err == nil {
		if s.lastIssue != "" {
			fmt.Fprintln(os.Stderr, "amq-bridge: amq-link ready again")
			s.lastIssue = ""
		}
	} else if msg := err.Error(); msg != s.lastIssue {
		fmt.Fprintln(os.Stderr, "amq-bridge:", msg)
		s.lastIssue = msg
	}
}

func (s *linkServices) close() {
	s.once.Do(func() {
		s.cancel()
		for _, l := range s.listeners {
			_ = l.Close()
		}
		s.workers.Wait()
	})
}

func (s *linkServices) serve(service linkipc.Service, l *linkipc.Listener) {
	for {
		pending, err := l.Accept()
		if err != nil {
			if s.ctx.Err() == nil {
				select {
				case s.failed <- fmt.Errorf("accept %s link: %w", service, err):
				default:
				}
			}
			return
		}
		if !s.ready.Load() {
			_ = pending.Close()
			continue
		}
		select {
		case s.slots <- struct{}{}:
			s.workers.Go(func() {
				defer func() { <-s.slots }()
				if err := s.receive(service, pending); err != nil && s.ctx.Err() == nil && !errors.Is(err, errExchangeBusy) {
					fmt.Fprintf(os.Stderr, "amq-bridge: incoming %s link: %v\n", service, err)
				}
			})
		default:
			_ = pending.Close()
		}
	}
}

func (s *linkServices) receive(service linkipc.Service, pending *linkipc.Pending) error {
	limit := defaultExchangeTimeout
	if service == linkipc.Who {
		limit = link.Opening
	}
	ctx, cancel := context.WithTimeout(s.ctx, limit)
	defer cancel()
	var release func()
	x, err := s.p.Accept(ctx, pending, service, func(opening context.Context, b linkipc.Binding) error {
		if service != linkipc.Mail {
			return nil
		}
		if err := s.p.VerifyRoot(); err != nil {
			return err
		}
		var err error
		release, err = admitMail(opening, b.Root, b.Host)
		if errors.Is(err, errExchangeBusy) {
			return fmt.Errorf("%w: %w", linkipc.RefusalBusy, err)
		}
		return err
	})
	if release != nil {
		defer release()
	}
	if err != nil {
		return err
	}
	defer func() { _ = x.Close() }()
	if service == linkipc.Mail {
		if err := exchangeMail(x, false); err != nil {
			return err
		}
		s.dialer.receivedMail(x.Binding.Host)
		return nil
	}
	project, err := s.p.Project(x.Binding)
	if err != nil {
		return err
	}
	binding, err := s.p.LocalWho(project)
	if err != nil {
		return err
	}
	local := inventory.Local{Base: s.p.Base, Binding: binding}
	err = xferv3.AnswerWho(x.Session, x.State.LocalKey, binding, func() (xferv3.WhoCard, error) {
		card, err := local.Card(time.Now())
		if err == nil && x.Binding.Invitation.Relay != "" {
			restrictCard(&card, binding.Scope.Session(), x.State.Snap.AllowIn)
		}
		return card, err
	})
	if err != nil {
		x.Reset()
		return err
	}
	return x.Finish()
}

// An invitation may expose only the seats that can receive mail on this
// binding. In particular a project lookup must not enumerate child sessions.
func restrictCard(card *xferv3.WhoCard, session string, seats []xferv3.Handle) {
	card.Agents = slices.DeleteFunc(card.Agents, func(a xferv3.WhoAgent) bool {
		h, err := xferv3.ParseHandle(a.Handle)
		return err != nil || a.Session != session || !slices.Contains(seats, h)
	})
}
