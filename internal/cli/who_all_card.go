package cli

import (
	"context"
	"net"

	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/inventory"
)

type whoLocal = inventory.Local

// whoLink is one connection whose peer the bridge handshake authenticated.
type whoLink struct {
	Session *xferv3.Session
	Conn    net.Conn
	Finish  func() error
}

// during runs one exchange and then closes the connection. The end of ctx
// closes it too, so a silent peer cannot hold the exchange.
func (l whoLink) during(ctx context.Context, exchange func() error) error {
	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(closed)
		_ = l.Conn.Close()
	})
	defer func() {
		if !stop() {
			<-closed
		}
		_ = l.Conn.Close()
	}()
	if deadline, ok := ctx.Deadline(); ok {
		if err := l.Conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	if err := exchange(); err != nil {
		return err
	}
	if l.Finish != nil {
		return l.Finish()
	}
	return nil
}
