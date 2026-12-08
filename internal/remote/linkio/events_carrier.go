package linkio

import (
	"context"
)

// eventsSubscribe sends events_subscribe/1 on the live session and routes
// the reply to the sink. Runs on its own goroutine so the carrier's
// welcome/Connected hook stays non-blocking. Lifecycle: cancelled when the
// connection (and its events worker) is closed.
func (c *Carrier) eventsSubscribe(ctx context.Context) {
	if c.cfg.Events == nil {
		return
	}
	body := c.cfg.Events.SubscribeBody()
	reply, err := c.Request(ctx, body)
	if err != nil {
		c.cfg.Logf("link %s: events subscribe transport error: %v", c.cfg.Name, err)
		return
	}
	c.cfg.Events.OnSubscribeReply(reply)
}

// EventsUnsubscribe sends events_unsubscribe/1 on the live session. Sink
// state handling (clearing stopped flags) belongs to the caller.
func (c *Carrier) EventsUnsubscribe(ctx context.Context) error {
	body := UnsubscribeBody()
	_, err := c.Request(ctx, body)
	return err
}

// UnsubscribeBody returns amq.remote.link.events_unsubscribe/1.
func UnsubscribeBody() map[string]string {
	return map[string]string{"schema": SchemaEventsUnsubscribe}
}
