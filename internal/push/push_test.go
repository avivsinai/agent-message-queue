//go:build darwin || linux

package push

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const origin = "https://push.example.invalid"
const board = "https://board.example.invalid"
const subscription = `{"endpoint":"https://fcm.googleapis.com/example"}`

func fixture(t *testing.T) *server {
	t.Helper()
	root := t.TempDir()
	if err := fsq.EnsureAgentDirs(root, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	id, err := fsq.StableTreeIdentity(root)
	if err != nil {
		t.Fatal(err)
	}
	st, err := open(t.TempDir(), id, origin, board)
	if err != nil {
		t.Fatal(err)
	}
	return &server{root: root, store: st}
}

func question(t *testing.T, root string) {
	t.Helper()
	now := time.Now()
	id, err := format.NewMessageID(now)
	if err != nil {
		t.Fatal(err)
	}
	h := format.Header{Schema: format.CurrentSchema, ID: id, From: "sender", To: []string{thread.HumanHandle}, Thread: "p2p/sender__user", Kind: format.KindQuestion, Subject: "Example question", Created: now.UTC().Format(time.RFC3339Nano)}
	raw, err := (format.Message{Header: h, Body: "Private body"}).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	identity, err := fsq.SnapshotDeliveryRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	queue, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = queue.Close() }()
	if _, err := fsq.DeliverToInbox(queue, thread.HumanHandle, id+".md", raw); err != nil {
		t.Fatal(err)
	}
}

func get(s *server, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("GET", s.store.Link(true)+path, nil))
	return w
}

func TestCountOnlyByDefault(t *testing.T) {
	s := fixture(t)
	question(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := get(s, "waiting").Body.String(); got != "{\"count\":1}\n" {
		t.Fatalf("unexpected count response %q", got)
	}
}

func TestDetailsOptInAndReload(t *testing.T) {
	s := fixture(t)
	question(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"true", "invalid", "false"} {
		if err := os.WriteFile(filepath.Join(s.store.dir, "details"), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.reload(); (err != nil) != (value == "invalid") {
			t.Fatalf("reload %s: %v", value, err)
		}
		got := get(s, "waiting").Body.String()
		if strings.Contains(got, "sender — Example question") != (value != "false") || strings.Contains(got, "Private body") {
			t.Fatalf("details for %s: %s", value, got)
		}
	}
}

func TestBoardTargetHasNoToken(t *testing.T) {
	s := fixture(t)
	if validOrigin(board+"/secret/") || validOrigin(board+"?token=secret") {
		t.Fatal("board origin accepted a page address")
	}
	if got := get(s, "target.js").Body.String(); got != `const boardLink = "https://board.example.invalid/open/";` {
		t.Fatalf("unexpected target %s", got)
	}
	if get(s, "board").Code != http.StatusNotFound {
		t.Fatal("unexpected board redirect")
	}
}

func TestLinkNeedsExplicitSecret(t *testing.T) {
	st := fixture(t).store
	if strings.Contains(st.Link(false), st.data.Secret) || st.Link(true) != origin+"/"+st.data.Secret+"/" {
		t.Fatal("wrong link disclosure")
	}
}

func TestSubscriptionChecks(t *testing.T) {
	s := fixture(t)
	for _, test := range []struct {
		name, host, from, body string
		want                   int
	}{
		{"host", "other.example.invalid", origin, subscription, 404},
		{"origin", "push.example.invalid", board, subscription, 403},
		{"push service", "push.example.invalid", origin, `{"endpoint":"https://example.invalid/device"}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", s.store.Link(true)+"subscribe", strings.NewReader(test.body))
			r.Host = test.host
			r.Header.Set("Origin", test.from)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != test.want || len(s.store.snapshot().Subscriptions) != 0 {
				t.Fatalf("unexpected response %d", w.Code)
			}
		})
	}
}

func TestUnreadableQueueKeepsPending(t *testing.T) {
	s := fixture(t)
	question(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(s.root, filepath.Join(t.TempDir(), "offline")); err != nil {
		t.Fatal(err)
	}
	if s.poll(t.Context()) == nil || get(s, "waiting").Code != 503 || len(s.store.snapshot().Pending) != 1 {
		t.Fatal("lost queue was treated as answered")
	}
}

// Only the local fake receives the request, after the production allowlist
// and signature checks have built it for the browser endpoint.
type localPush struct {
	target    *url.URL
	transport http.RoundTripper
}

func (p localPush) RoundTrip(req *http.Request) (*http.Response, error) {
	local := req.Clone(req.Context())
	local.URL.Scheme, local.URL.Host, local.Host = p.target.Scheme, p.target.Host, p.target.Host
	return p.transport.RoundTrip(local)
}

func TestEmptyPushOnceAcrossRestart(t *testing.T) {
	s := fixture(t)
	var calls atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) != 0 || r.Method != "POST" || !strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
			t.Error("expected one authenticated empty push")
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer fake.Close()
	target, err := url.Parse(fake.URL)
	if err != nil {
		t.Fatal(err)
	}
	s.client = pushClient()
	s.client.Transport = localPush{target, fake.Client().Transport}
	page := httptest.NewServer(s)
	defer page.Close()
	req, err := http.NewRequest("POST", page.URL+"/"+s.store.data.Secret+"/subscribe", strings.NewReader(subscription))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "push.example.invalid"
	req.Header.Set("Origin", origin)
	resp, err := page.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("subscribe status %d", resp.StatusCode)
	}
	question(t, s.root)
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, err := load(s.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	again := &server{root: s.root, client: s.client, store: st}
	if err := again.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || len(st.snapshot().Subscriptions) != 1 {
		t.Fatal("expected one push and a retained subscription")
	}
}

func sessionQuestion(t *testing.T, s *server, name string) string {
	t.Helper()
	dir := filepath.Join(s.root, name)
	if err := fsq.EnsureAgentDirs(dir, thread.HumanHandle); err != nil {
		t.Fatal(err)
	}
	question(t, dir)
	return dir
}

// Review finding: an archived session with a pending request blocked all
// future notifications, even after the companion restarted.
func TestArchivedSessionAllowsNewNotifications(t *testing.T) {
	s := fixture(t)
	demo := sessionQuestion(t, s, "demo")
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(demo, filepath.Join(t.TempDir(), "archive")); err != nil {
		t.Fatal(err)
	}
	sessionQuestion(t, s, "other")
	st, err := load(s.store.dir)
	if err != nil {
		t.Fatal(err)
	}
	again := &server{root: s.root, store: st}
	if fresh, err := again.scan(); err != nil || !fresh {
		t.Fatalf("new request after archive: fresh=%t, err=%v", fresh, err)
	}
	pending := st.snapshot().Pending
	if len(pending) != 1 {
		t.Fatal("expected one pending request")
	}
	for _, held := range pending {
		if !slices.Equal(held, sessions{"other"}) {
			t.Fatal("expected only the new session's request")
		}
	}
}

func TestMissingAgentsInExistingSessionKeepsPending(t *testing.T) {
	s := fixture(t)
	demo := sessionQuestion(t, s, "demo")
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(demo, "agents"), filepath.Join(t.TempDir(), "offline")); err != nil {
		t.Fatal(err)
	}
	if err := s.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := get(s, "waiting").Body.String(); got != "{\"count\":1,\"partial\":true}\n" || len(s.store.snapshot().Pending) != 1 {
		t.Fatalf("incomplete session was treated as removed: %s", got)
	}
}

// Review finding: the push provider received a placeholder contact.
func TestPushUsesPublicProjectContact(t *testing.T) {
	token, err := vapid(fixture(t).store.key, "https://example.invalid/device", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, payload, _ := strings.Cut(token, ".")
	payload, _, _ = strings.Cut(payload, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	var claims struct{ Sub string }
	if err != nil || json.Unmarshal(raw, &claims) != nil || claims.Sub != "https://github.com/avivsinai/agent-message-queue" {
		t.Fatal("missing public VAPID contact")
	}
}
