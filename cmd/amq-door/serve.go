package main

import (
	"container/list"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/avivsinai/agent-message-queue/internal/selfupgrade"
)

const (
	maxBody            = 1 << 20
	maxRequests        = 256
	maxMailboxRequests = 8
	maxLoginsPerMinute = 30
	// maxRefusedPerMinute bounds the refused bearers of the whole door.
	maxRefusedPerMinute = 30
	maxClients          = 10000
	pollInterval        = 5 * time.Second
	upgradeInterval     = 3 * time.Minute
	sweepInterval       = time.Hour
)

const loginExtra = "amq-door"

// loginOf is the login that the bearer check accepted for this request.
func loginOf(extra *mcp.RequestExtra) (login, bool) {
	if extra == nil || extra.TokenInfo == nil {
		return login{}, false
	}
	l, ok := extra.TokenInfo.Extra[loginExtra].(login)
	return l, ok
}

// bearerLogin is the login that a bearer token claims.
func bearerLogin(token string) (login, bool) {
	name, ok := secretName(token)
	return login{name: name, hash: hashSecret(token)}, ok
}

func (d *door) verify(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	l, ok := bearerLogin(token)
	if !ok {
		d.bearers.refuse()
		return nil, auth.ErrInvalidToken
	}
	name := l.name
	err := d.state.check(l, d.config.Load())
	if errors.Is(err, errRevoked) {
		d.bearers.refuse()
		d.bearers.forget(l)
		return nil, auth.ErrInvalidToken
	}
	if err != nil {
		d.bearers.refuse()
		d.log.Printf("check the login of %s: %v", name, err)
		return nil, errors.New("the door could not check the login")
	}
	d.bearers.accept(l)
	return &auth.TokenInfo{UserID: name, Scopes: []string{mailScope}, Extra: map[string]any{loginExtra: l}}, nil
}

type limitEntry struct {
	key    string
	window time.Time
	count  int
}

// limiter counts requests for each key in one-minute windows and bounds memory
// with LRU eviction of the oldest entries.
type limiter struct {
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
}

func (l *limiter) allow(key string, limit int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.entries == nil {
		l.entries = map[string]*list.Element{}
	}
	for range 8 {
		back := l.order.Back()
		if back == nil || now.Sub(back.Value.(*limitEntry).window) < time.Minute {
			break
		}
		delete(l.entries, back.Value.(*limitEntry).key)
		l.order.Remove(back)
	}
	if elem, seen := l.entries[key]; seen {
		entry := elem.Value.(*limitEntry)
		if now.Sub(entry.window) >= time.Minute {
			entry.window = now
			entry.count = 0
		}
		l.order.MoveToFront(elem)
		entry.count++
		return entry.count <= limit
	}
	for len(l.entries) >= maxClients {
		back := l.order.Back()
		if back == nil {
			break
		}
		delete(l.entries, back.Value.(*limitEntry).key)
		l.order.Remove(back)
	}
	entry := &limitEntry{key: key, window: now, count: 1}
	l.entries[key] = l.order.PushFront(entry)
	return entry.count <= limit
}

func (l *limiter) maxCount(now time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	peak := 0
	for _, elem := range l.entries {
		entry := elem.Value.(*limitEntry)
		if now.Sub(entry.window) < time.Minute && entry.count > peak {
			peak = entry.count
		}
	}
	return peak
}

// bearers bounds the file checks that refused bearers cause. When the count of
// one minute is used up, only a bearer that the door knows gets a file check,
// so a stranger cannot shut out an agent that works.
type bearers struct {
	mu      sync.Mutex
	window  time.Time
	refused int
	// known holds the last hashes that the door accepted or issued, at most
	// maxTokens for each mailbox.
	known map[string][]string
}

// admit reports whether the bearer in the header may get a file check. A
// request without a bearer needs none.
func (b *bearers) admit(header string) bool {
	// The bearer check reads the header in the same way.
	fields := strings.Fields(header)
	if len(fields) != 2 || !strings.EqualFold(fields[0], "bearer") {
		return true
	}
	l, _ := bearerLogin(fields[1])
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refused < maxRefusedPerMinute || time.Since(b.window) >= time.Minute || slices.Contains(b.known[l.name], l.hash)
}

func (b *bearers) refuse() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := time.Now(); now.Sub(b.window) >= time.Minute {
		b.window, b.refused = now, 0
	}
	b.refused++
}

func (b *bearers) accept(l login) {
	b.mu.Lock()
	defer b.mu.Unlock()
	hashes := b.known[l.name]
	if slices.Contains(hashes, l.hash) {
		return
	}
	if b.known == nil {
		b.known = map[string][]string{}
	}
	hashes = append(hashes, l.hash)
	b.known[l.name] = hashes[max(0, len(hashes)-maxTokens):]
}

func (b *bearers) forget(l login) {
	b.mu.Lock()
	defer b.mu.Unlock()
	hashes := slices.DeleteFunc(b.known[l.name], func(hash string) bool { return hash == l.hash })
	if len(hashes) > 0 {
		b.known[l.name] = hashes
	} else {
		delete(b.known, l.name)
	}
}

func (b *bearers) currentRefused(now time.Time) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.window.IsZero() || now.Sub(b.window) >= time.Minute {
		return 0
	}
	return b.refused
}

// clientKeyOf groups the addresses that one IPv6 client normally controls.
// Behind a proxy, the client is the last entry of X-Forwarded-For: the proxy
// wrote it, and a client can write only the entries before it.
func clientKeyOf(r *http.Request, proxied bool) string {
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return ""
	}
	ip := remote.Addr()
	if proxied {
		entries := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if client, err := netip.ParseAddr(strings.TrimSpace(entries[len(entries)-1])); err == nil {
			ip = client
		}
	}
	ip = ip.Unmap()
	if ip.Is6() {
		prefix, _ := ip.WithZone("").Prefix(64)
		return prefix.String()
	}
	return ip.String()
}

func tooMany(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	http.Error(w, "too many requests", http.StatusTooManyRequests)
}

// gate bounds the requests that run at the same time.
type gate struct {
	mu      sync.Mutex
	running map[string]int
}

func (g *gate) enter(key string, limit int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running == nil {
		g.running = map[string]int{}
	}
	if g.running[key] >= limit {
		return false
	}
	g.running[key]++
	return true
}

func (g *gate) leave(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running[key]--; g.running[key] == 0 {
		delete(g.running, key)
	}
}

func (g *gate) count(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.running[key]
}

func (g *gate) maxCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	peak := 0
	for _, n := range g.running {
		if n > peak {
			peak = n
		}
	}
	return peak
}

// handler serves the tools and the login at the configured origin.
func (d *door) handler(clientKey []byte) http.Handler {
	login := &oauthServer{door: d, key: clientKey}
	cfg := d.config.Load()
	server := d.mcpServer()
	tools := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{
		// Each request stands alone: only its bearer token names the mailbox.
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: maxBody,
		// The Host check below is stricter.
		DisableLocalhostProtection: true,
	})
	if d.metrics == nil {
		d.metrics = newDoorMetrics(newGeneration(), time.Now().UTC(), cfg.endsTLS())
	}
	metrics := d.metrics
	limited := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := auth.TokenInfoFromContext(r.Context()).UserID
		if !metrics.requests.allow(name, d.config.Load().RequestsPerMinute) || !metrics.inFlight.enter(name, maxMailboxRequests) {
			tooMany(w)
			return
		}
		defer metrics.inFlight.leave(name)
		tools.ServeHTTP(w, r)
	})
	const metadataPath = "/.well-known/oauth-protected-resource"
	public := func(lim *limiter, next http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !lim.allow(clientKeyOf(r, !cfg.endsTLS()), maxLoginsPerMinute) {
				tooMany(w)
				return
			}
			next(w, r)
		})
	}
	mux := http.NewServeMux()
	checked := auth.RequireBearerToken(d.verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: cfg.Origin + metadataPath + mcpPath, AllowMissingExpiration: true,
	})(limited)
	mux.HandleFunc(mcpPath, func(w http.ResponseWriter, r *http.Request) {
		if !d.bearers.admit(r.Header.Get("Authorization")) {
			tooMany(w)
			return
		}
		checked.ServeHTTP(w, r)
	})
	metadata := auth.ProtectedResourceMetadataHandler(login.resourceMetadata())
	mux.Handle(metadataPath, metadata)
	mux.Handle(metadataPath+mcpPath, metadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", login.serverMetadata)
	mux.HandleFunc("GET /.well-known/openid-configuration", login.serverMetadata)
	mux.Handle("GET "+authorizePath, public(&metrics.authorizeLimit, login.authorize))
	mux.Handle("POST "+authorizePath, http.NewCrossOriginProtection().Handler(public(&metrics.authorizeLimit, login.authorize)))
	mux.Handle("POST "+tokenPath, public(&metrics.tokenLimit, login.token))
	registerHandler := public(&metrics.registerLimit, login.register)
	mux.HandleFunc("POST "+registerPath, func(w http.ResponseWriter, r *http.Request) {
		if d.config.Load().DisableDynamicRegistration {
			http.NotFound(w, r)
			return
		}
		registerHandler.ServeHTTP(w, r)
	})
	host := cfg.host()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "wrong host", http.StatusMisdirectedRequest)
			return
		}
		if !metrics.total.enter("", maxRequests) {
			tooMany(w)
			return
		}
		defer metrics.total.leave("")
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// changes writes a repeated text for one subject once.
type changes struct {
	log  *log.Logger
	last map[string]string
}

func (c *changes) report(subject string, err error) {
	text := ""
	if err != nil {
		text = err.Error()
	}
	if text != "" && text != c.last[subject] {
		c.log.Printf("%s: %s", subject, text)
	}
	c.last[subject] = text
}

// reload applies a valid edit of the settings and keeps the last good ones
// after a refused edit. The queue root, origin and listen address stay, and so
// does the side that ends TLS.
func (d *door) reload(certificate *atomic.Pointer[tls.Certificate]) error {
	next, err := loadConfig(d.state.dir)
	if err != nil {
		return err
	}
	running := d.config.Load()
	var later error
	if next.endsTLS() != running.endsTLS() {
		later = errors.New("a change between TLS in the door and TLS in a proxy applies after a restart")
		next.TLSCert, next.TLSKey = running.TLSCert, running.TLSKey
	} else if next.Origin != running.Origin || next.Listen != running.Listen || next.Root != running.Root {
		later = errors.New("a changed origin, listen or root applies after a restart")
	}
	next.Origin, next.Listen, next.Root = running.Origin, running.Listen, running.Root
	pair, err := loadCertificate(next)
	if err != nil {
		return err
	}
	certificate.Store(pair)
	d.config.Store(next)
	if d.metrics != nil && !reflect.DeepEqual(running, next) {
		d.metrics.configGen.Add(1)
	}
	return later
}

// loadCertificate returns no certificate when a proxy ends TLS.
func loadCertificate(cfg *config) (*tls.Certificate, error) {
	if !cfg.endsTLS() {
		return nil, nil
	}
	pair, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
	if err != nil {
		return nil, err
	}
	host := cfg.host()
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if err := pair.Leaf.VerifyHostname(host); err != nil {
		return nil, err
	}
	return &pair, nil
}

// serve answers on the listener until the server stops.
func (c *config) serve(server *http.Server, listener net.Listener) error {
	if c.endsTLS() {
		return server.ServeTLS(listener, "", "")
	}
	return server.Serve(listener)
}

func runUp(ctx context.Context, stderr io.Writer, noUpgrade bool) error {
	logger := log.New(stderr, "amq-door: ", log.LstdFlags)
	// net/http writes unexpected data of a webhook receiver to the standard
	// logger, and receiver data must stay out of the log.
	log.SetOutput(io.Discard)
	state, err := openState()
	if err != nil {
		return err
	}
	generation := newGeneration()
	release, ok, err := acquireUpLock(filepath.Join(state.dir, "locks", upLockName), generation)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("another amq-door up already runs with these settings")
	}
	defer func() {
		_ = os.Remove(filepath.Join(state.dir, statusFileName))
		release()
	}()
	cfg, err := loadConfig(state.dir)
	if err != nil {
		return err
	}
	pair, err := loadCertificate(cfg)
	if err != nil {
		return err
	}
	var certificate atomic.Pointer[tls.Certificate]
	certificate.Store(pair)
	key, err := state.clientKey()
	if err != nil {
		return err
	}
	d := &door{
		state:   state,
		log:     logger,
		metrics: newDoorMetrics(generation, time.Now().UTC(), cfg.endsTLS()),
	}
	d.config.Store(cfg)
	d.amq = newAMQ(d.config.Load, state.dir)
	if d.project, err = d.amq.project(ctx); err != nil {
		return err
	}
	refresh := selfupgrade.NewController(selfupgrade.Config{ProcessKey: "door", BinaryName: "amq-door",
		RunningVersion: version, StateDir: state.dir, NoSelfUpgrade: noUpgrade, Logger: logger})
	handler := d.handler(key)
	changed := &changes{log: logger, last: map[string]string{}}
	ringer := newRinger(d)
	settled := false
	for {
		server := &http.Server{
			Handler:           handler,
			ErrorLog:          log.New(io.Discard, "", 0),
			ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
			WriteTimeout: toolTimeout + 30*time.Second, IdleTimeout: time.Minute, MaxHeaderBytes: 32 << 10,
			TLSConfig: doorTLSConfig(&certificate),
			ConnState: d.metrics.connState,
		}
		listener, err := net.Listen("tcp", cfg.Listen)
		if err != nil {
			return err
		}
		failed := make(chan error, 1)
		go func() { failed <- cfg.serve(server, listener) }()
		logger.Printf("serving %s on %s", cfg.resource(), listener.Addr())
		candidate, err := d.serveUntilUpgrade(ctx, failed, func(now time.Time) *selfupgrade.ImageEvidence {
			if !settled {
				err := refresh.Settle(now)
				changed.report("settle the last upgrade", err)
				settled = err == nil
				return nil
			}
			if decision := refresh.Check(now); decision.State == selfupgrade.StateReady {
				return &decision.Candidate
			}
			return nil
		}, ringer, &certificate, changed)
		stopCtx, cancel := context.WithTimeout(context.Background(), toolTimeout+commandTimeout)
		stopErr := server.Shutdown(stopCtx)
		cancel()
		ringer.wg.Wait()
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return stopErr
		}
		// No request runs now, so a new image can take this process.
		now := time.Now()
		if stopErr != nil {
			changed.report("upgrade", fmt.Errorf("a request did not end: %w", stopErr))
		} else if err := refresh.Arm(*candidate, now); err != nil {
			changed.report("upgrade", err)
		} else if err := refresh.Replace(now, os.Args, os.Environ()); err != nil {
			changed.report("upgrade", err)
		}
	}
}

// doorTLSConfig requires TLS 1.3 and prefers hybrid post-quantum key exchange
// (X25519MLKEM768) so direct HTTPS listeners cannot be downgraded to TLS 1.2.
func doorTLSConfig(certificate *atomic.Pointer[tls.Certificate]) *tls.Config {
	return &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768, tls.X25519},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return certificate.Load(), nil
		},
	}
}

// serveUntilUpgrade does the periodic work beside the server. It returns when
// the door must stop, or with the newer release that must replace it.
func (d *door) serveUntilUpgrade(ctx context.Context, failed <-chan error, upgrade func(time.Time) *selfupgrade.ImageEvidence, ringer *ringer, certificate *atomic.Pointer[tls.Certificate], changed *changes) (*selfupgrade.ImageEvidence, error) {
	poll := time.NewTicker(pollInterval)
	defer poll.Stop()
	upgrades := time.NewTicker(upgradeInterval)
	defer upgrades.Stop()
	var swept time.Time
	var notify <-chan struct{}
	if d.metrics != nil {
		notify = d.metrics.notify
	}
	tick := func() {
		changed.report("settings", d.reload(certificate))
		changed.report("webhooks", ringer.pass(ctx))
		changed.report("status", d.writeStatus(time.Now()))
		if now := time.Now(); now.Sub(swept) >= sweepInterval {
			changed.report("old results", d.state.sweepResults(now))
			swept = now
		}
	}
	tick()
	for {
		select {
		case <-ctx.Done():
			return nil, nil
		case err := <-failed:
			return nil, err
		case now := <-upgrades.C:
			if candidate := upgrade(now); candidate != nil {
				return candidate, nil
			}
		case <-notify:
			changed.report("status", d.writeStatus(time.Now()))
		case <-poll.C:
			tick()
		}
	}
}
