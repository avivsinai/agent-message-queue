package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/lock"
)

const (
	webhookTimeout = 10 * time.Second
	webhookText    = "you have mail"
)

// reminders are the times after the first call at which the webhook is called
// again while mail still waits.
var reminders = []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour}

// ring is the webhook schedule of one mailbox.
type ring struct {
	first time.Time
	calls int
}

// due reports whether the webhook must be called now. An empty mailbox starts
// the schedule again.
func (r *ring) due(waiting bool, now time.Time) bool {
	switch {
	case !waiting:
		*r = ring{}
		return false
	case r.calls == 0:
		*r = ring{first: now, calls: 1}
		return true
	case r.calls > len(reminders) || now.Sub(r.first) < reminders[r.calls-1]:
		return false
	}
	// One late call stands for every reminder that is already past.
	for r.calls <= len(reminders) && now.Sub(r.first) >= reminders[r.calls-1] {
		r.calls++
	}
	return true
}

// ringer calls the webhooks of the mailboxes in which mail waits.
type ringer struct {
	door  *door
	post  func(ctx context.Context, address string) error
	now   func() time.Time
	mu    sync.Mutex
	rings map[string]*ring
	busy  map[string]bool
	// failed holds the last logged failure of each mailbox.
	failed map[string]string
	wg     sync.WaitGroup
}

func newRinger(d *door) *ringer {
	client := webhookClient()
	return &ringer{
		door: d, now: time.Now, rings: map[string]*ring{}, busy: map[string]bool{}, failed: map[string]string{},
		post: func(ctx context.Context, address string) error { return callWebhook(ctx, client, address) },
	}
}

// pass starts one check for each mailbox with a webhook. A slow receiver
// delays only its own mailbox.
func (r *ringer) pass(ctx context.Context) error {
	names, err := r.door.state.seatNames()
	if err != nil {
		return err
	}
	for _, name := range names {
		r.mu.Lock()
		skip := r.busy[name]
		r.busy[name] = true
		r.mu.Unlock()
		if skip {
			continue
		}
		r.wg.Go(func() {
			text := ""
			if err := r.check(ctx, name); err != nil && ctx.Err() == nil {
				text = err.Error()
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if text != "" && text != r.failed[name] {
				r.door.log.Printf("webhook of %s: %s", name, text)
			}
			r.failed[name] = text
			delete(r.busy, name)
		})
	}
	return nil
}

// check holds the ring lock, so amq-door remove returns after the last call.
func (r *ringer) check(ctx context.Context, name string) error {
	release, ok, err := lock.TryExclusive(r.door.state.lockPath(name, lockRing))
	if err != nil || !ok {
		return err
	}
	defer release()
	record, err := r.door.state.readSeat(name)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if !record.serves(r.door.config.Load()) || record.Webhook == "" {
		delete(r.rings, name)
		r.mu.Unlock()
		return nil
	}
	schedule := r.rings[name]
	if schedule == nil {
		schedule = &ring{}
		r.rings[name] = schedule
	}
	r.mu.Unlock()
	count, err := r.door.amq.waiting(ctx, name, 1)
	if err != nil {
		return err
	}
	if !schedule.due(count > 0, r.now()) {
		return nil
	}
	return r.post(ctx, record.Webhook)
}

func validateWebhook(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Fragment != "" {
		return errors.New("the webhook must be an https address")
	}
	return nil
}

func webhookClient() *http.Client {
	dialer := &net.Dialer{Timeout: webhookTimeout, Control: func(_, address string, _ syscall.RawConn) error {
		return requirePublic(address)
	}}
	return &http.Client{
		Timeout: webhookTimeout,
		Transport: &http.Transport{
			DialContext: dialer.DialContext, TLSHandshakeTimeout: webhookTimeout,
			MaxResponseHeaderBytes: 16 << 10, DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func callWebhook(ctx context.Context, client *http.Client, address string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(webhookText))
	if err != nil {
		return errors.New("the address is not valid")
	}
	req.Header.Set("Content-Type", "text/plain; charset=utf-8")
	resp, err := client.Do(req)
	if err != nil {
		return webhookFailure(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("the receiver answered with status %d", resp.StatusCode)
	}
	return nil
}

// webhookFailure names the class of a failed call. The text of err can hold the
// address, its credential, or data from the receiver, so it is never logged.
func webhookFailure(err error) error {
	var timeout net.Error
	var lookup *net.DNSError
	var certificate *tls.CertificateVerificationError
	var network *net.OpError
	switch {
	case errors.Is(err, errNotPublic):
		return errNotPublic
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the receiver did not answer in time")
	case errors.As(err, &lookup):
		return errors.New("the host name was not found")
	case errors.As(err, &certificate):
		return errors.New("the certificate of the receiver is not valid")
	case errors.As(err, &network) && network.Op == "dial":
		return errors.New("the connection to the receiver failed")
	}
	return errors.New("the receiver gave no valid HTTPS answer")
}

// notPublic are the special ranges that the netip predicates do not cover.
var notPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

var globalV6 = netip.MustParsePrefix("2000::/3")

var errNotPublic = errors.New("the webhook address is not public")

// requirePublic refuses a private or local destination. It sees the address
// that the connection really uses, so a DNS answer cannot change later.
func requirePublic(address string) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return errNotPublic
	}
	ip := target.Addr().Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Is6() && !globalV6.Contains(ip) {
		return errNotPublic
	}
	for _, prefix := range notPublic {
		if prefix.Contains(ip) {
			return errNotPublic
		}
	}
	own, err := net.InterfaceAddrs()
	if err != nil {
		return err
	}
	for _, addr := range own {
		if local, ok := addr.(*net.IPNet); ok && local.IP.Equal(ip.AsSlice()) {
			return errNotPublic
		}
	}
	return nil
}
