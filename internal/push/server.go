package push

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/route"
)

//go:embed web
var web embed.FS

// checkBase refuses a session folder, whose requests are only a part of the
// queue.
func checkBase(root string) error {
	if err := route.ValidateSessionRoot(root); err != nil {
		return fmt.Errorf("base queue: %w", err)
	}
	if base := (route.Walker{}).ClassifyRoot(root); base != "" {
		return fmt.Errorf("--root is a session folder, use its base queue: --root %s", base)
	}
	return nil
}

// Serve binds only IPv4 loopback. The private reverse proxy terminates TLS.
func Serve(ctx context.Context, root, origin, board string, port int) error {
	if err := errors.Join(checkOrigin("--origin", origin), checkOrigin("--board-origin", board)); err != nil {
		return err
	}
	if origin == board {
		return errors.New("use two distinct origins")
	}
	if err := checkBase(root); err != nil {
		return err
	}
	id, err := fsq.StableTreeIdentity(root)
	if err != nil {
		return err
	}
	dir, err := privateDir()
	if err != nil {
		return err
	}
	release, ok, err := lock.TryExclusive(filepath.Join(dir, "serve.lock"))
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("another amq-push is running")
	}
	defer release()
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	st, err := open(dir, id, origin, board)
	if err != nil {
		return err
	}
	s := &server{store: st, client: pushClient(), root: root}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln); cancel() }()
	s.watch(ctx)
	shutdown, stop := context.WithTimeout(context.Background(), 15*time.Second)
	defer stop()
	if err := srv.Shutdown(shutdown); err != nil {
		return err
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	d := s.store.snapshot()
	host := strings.TrimPrefix(d.Origin, "https://")
	secret, name, ok := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
	if !ok || r.Host != host || subtle.ConstantTimeCompare([]byte(secret), []byte(d.Secret)) != 1 {
		http.NotFound(w, r)
		return
	}
	if values := r.Header.Values("Origin"); (len(values) != 0 || r.Method == http.MethodPost) && (len(values) != 1 || values[0] != d.Origin) {
		http.Error(w, "wrong origin", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && (name == "subscribe" || name == "unsubscribe") {
		var in struct {
			Endpoint string `json:"endpoint"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) != nil || pushHost(in.Endpoint) != nil {
			http.Error(w, "invalid push address", http.StatusBadRequest)
			return
		}
		if err := s.store.subscribe(in.Endpoint, name == "subscribe"); err != nil {
			http.Error(w, "cannot update subscription", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch name {
	case "key":
		_, _ = w.Write([]byte(s.store.publicKey()))
	case "waiting":
		v, ready := s.view()
		if !ready {
			http.Error(w, "queue unavailable", http.StatusServiceUnavailable)
			return
		}
		h.Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	case "target.js":
		h.Set("Content-Type", "text/javascript")
		target, _ := json.Marshal(d.Board + "/open/")
		_, _ = fmt.Fprintf(w, "const boardLink = %s;", target)
	default:
		if name == "" {
			name = "index.html"
		}
		kind := map[string]string{
			"index.html":      "text/html; charset=utf-8",
			"app.js":          "text/javascript",
			"sw.js":           "text/javascript",
			"style.css":       "text/css",
			"app.webmanifest": "application/manifest+json",
			"icon.svg":        "image/svg+xml",
		}[name]
		if kind == "" {
			http.NotFound(w, r)
			return
		}
		h.Set("Content-Type", kind)
		raw, _ := web.ReadFile("web/" + name)
		_, _ = w.Write(raw)
	}
}
