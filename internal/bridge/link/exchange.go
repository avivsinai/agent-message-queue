package link

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge/linkipc"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
)

// Exchange carries one authenticated session on one local socket. Close it
// on every path. Successful callers finish both directions before Close.
type Exchange struct {
	*linkipc.Conn
	Session *xferv3.Session
	State   xferv3.HostState
	Binding linkipc.Binding

	ctx      context.Context
	cancel   context.CancelCauseFunc
	provider *Provider
	grant    *linkipc.Grant
	workers  sync.WaitGroup
	once     sync.Once
}

func newExchange(ctx context.Context, p *Provider) *Exchange {
	ctx, cancel := context.WithCancelCause(ctx)
	return &Exchange{ctx: ctx, cancel: cancel, provider: p}
}

func (x *Exchange) register(opening context.Context, b linkipc.Binding) error {
	return x.provider.Current(opening, b, func(pair xferv3.Pairing) error {
		state, err := xferv3.StateForPairing(b.Root, pair)
		if err != nil {
			return err
		}
		if state.Local != x.provider.Host {
			return errors.New("local bridge host changed")
		}
		grant, err := x.provider.registry.Outbound(b.Service, b.ID, x.cancel)
		if err != nil {
			return err
		}
		x.Binding, x.grant, x.State = b, grant, state
		// The admission context ends immediately after opening. The grant
		// and the revocation watcher live for the exchange instead.
		x.workers.Go(x.follow)
		return opening.Err()
	})
}

func (x *Exchange) current(ctx context.Context) error {
	return x.provider.Current(ctx, x.Binding, func(pair xferv3.Pairing) error {
		if !slices.Equal(pair.AllowIn, x.State.Snap.AllowIn) {
			return linkipc.ErrRevoked
		}
		return x.ctx.Err()
	})
}

// A pairing writer may be another process. An idle stream must also see
// loss of a grant, a root replacement or a local recipient change.
func (x *Exchange) follow() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-x.ctx.Done():
			return
		case <-ticker.C:
			if err := x.current(x.ctx); err != nil {
				x.cancel(err)
				return
			}
		}
	}
}

func (x *Exchange) authenticate(conn *linkipc.Conn, initiator bool, end time.Time) (*Exchange, error) {
	x.Conn = conn
	if t := conn.OpenDeadline(); t.Before(end) {
		end = t
	}
	fail := func(err error) (*Exchange, error) {
		_ = x.Close()
		return nil, fmt.Errorf("authenticate %s: %w", x.Binding.Host, err)
	}
	if !time.Now().Before(end) {
		return fail(context.DeadlineExceeded)
	}
	if err := conn.SetDeadline(end); err != nil {
		return fail(err)
	}
	session, err := x.State.Handshake(conn, initiator)
	if err != nil {
		return fail(err)
	}
	if !time.Now().Before(end) {
		return fail(context.DeadlineExceeded)
	}
	deadline, _ := x.ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return fail(err)
	}
	opening, stop := context.WithDeadline(x.ctx, end)
	defer stop()
	if err := x.current(opening); err != nil {
		return fail(err)
	}
	x.Session = session
	return x, nil
}

// Finish sends FIN and reads the peer's FIN concurrently. Even a transport
// without a write buffer can then finish both sides at once.
func (x *Exchange) Finish() error {
	sent := make(chan error, 1)
	go func() { sent <- x.CloseWrite() }()
	var extra [1]byte
	n, err := x.Read(extra[:])
	if n != 0 || !errors.Is(err, io.EOF) {
		x.Reset()
		<-sent
		if err == nil {
			return errors.New("unexpected bytes after link exchange")
		}
		return err
	}
	if err := <-sent; err != nil {
		return err
	}
	if err := context.Cause(x.ctx); err != nil {
		return err
	}
	return x.current(x.ctx)
}

func (x *Exchange) Close() error {
	x.once.Do(func() {
		if x.Conn != nil {
			_ = x.Conn.Close()
		}
		x.cancel(context.Canceled)
		x.workers.Wait()
		if x.grant != nil {
			x.grant.Release()
		}
	})
	return nil
}
