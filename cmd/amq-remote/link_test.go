package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/fake"
	"github.com/avivsinai/agent-message-queue/internal/remote/ipc"
	"github.com/avivsinai/agent-message-queue/internal/remote/linkio"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/internal/remote/registry"
	"github.com/avivsinai/agent-message-queue/internal/remote/requests"
	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

// link remove retires the sink and deletes the device key; afterwards the
// router settles that sink's records without any network, while a sink that
// is merely not running stays owed.
func TestLinkRemoveRetiresSink(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, stateDirName)
	key, err := linkio.MintDeviceKey(stateDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	if err := linkio.WritePin(stateDir, "example", linkio.Pin{ServerID: "srv_example"}); err != nil {
		t.Fatal(err)
	}
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link"}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}

	if _, code, err := linkRemove([]string{"--root", root, "example"}, io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link remove = %d, %v", code, err)
	}
	if _, err := os.Stat(filepath.Join(linkio.LinkDir(stateDir, "example"), "device.key")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("device key still present: %v", err)
	}
	if got, err := manifest.Load(manifest.DefaultPath(stateDir)); err != nil || len(got.Links) != 0 {
		t.Fatalf("manifest still lists the link: %+v, %v", got.Links, err)
	}

	ls := newLinkSet(root, stateDir, manifest.DefaultPath(stateDir), "test", io.Discard)
	snap := protocol.Snapshot{RequestRef: "amqr1_example", Revision: 3}
	if err := ls.publish(snap, map[string]string{"carrier": "link", "sink": key.Host()}); err != nil {
		t.Fatalf("publish for the retired sink = %v, want nil (settled)", err)
	}
	if err := ls.publish(snap, map[string]string{"carrier": "link", "sink": "link-0000000000000000"}); !errors.Is(err, errCarrierUnavailable) {
		t.Fatalf("publish for a sink that is not running = %v, want unavailable", err)
	}
}

// newTestLinkAddServer starts a fake link info/redeem server for linkAdd tests
// and returns the server, the consent key it issues, and its fingerprint.
func newTestLinkAddServer(t *testing.T, info linkInfo) (*httptest.Server, linkio.ConsentKey, string) {
	t.Helper()
	ck := linkio.ConsentKey{
		CredentialID: "C32Z2-E6ARE-BkrOVOybpw",
		SPKI:         "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE",
		Alg:          -7,
		RPID:         "sign.example.test",
		Origin:       "https://sign.example.test",
	}
	fp, err := linkio.Fingerprint(ck)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/link/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(info)
	})
	mux.HandleFunc("POST /api/v1/link/redeem", func(w http.ResponseWriter, r *http.Request) {
		var req redeemRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		spki, _ := base64.RawURLEncoding.DecodeString(req.DeviceKey)
		pub, err := x509.ParsePKIXPublicKey(spki)
		sig, _ := base64.RawURLEncoding.DecodeString(req.Signature)
		if err != nil || req.Code != "K7Q4-M2XD" || !ed25519.Verify(pub.(ed25519.PublicKey), linkio.RedeemMessage(info.ServerID, req.Code, req.TS), sig) {
			http.Error(w, "bad redeem", http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(redeemReply{
			DeviceID:    linkio.HostOf(spki),
			ServerID:    info.ServerID,
			User:        "Example User",
			ConsentKeys: []linkio.ConsentKey{ck},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, ck, fp
}

// link add redeems the code, pins the consent key whose fingerprint the user
// typed, and declares the link in the manifest.
//
// Regression (first-run audit, finding 1): link add in a plain terminal
// needed --root or AM_ROOT, and attach --self --link in a session with
// another root found no link. The link now lives in the machine root, link
// add starts its endpoint, and a session with its own AM_ROOT shares through
// the machine root. The pin keeps the tool profiles the server grants, which
// attach checks --tools against (finding 8).
func TestLinkAddPinsTypedFingerprint(t *testing.T) {
	profiles := []string{"read"}
	srv, ck, fp := newTestLinkAddServer(t, linkInfo{
		ServerID:     "srv_example",
		LinkURL:      "wss://link.example.test/api/v1/link",
		ToolProfiles: &profiles,
	})

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AM_ROOT", "") // a plain terminal
	bindDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(bindDir, "remote", "binding.json"))
	var started string
	prevStart := startEndpoint
	startEndpoint = func(root, _ string) error { started = root; return nil }
	t.Cleanup(func() { startEndpoint = prevStart })

	machine := filepath.Join(home, ".amq", "remote", "root")
	stateDir := filepath.Join(machine, stateDirName)
	typed := strings.NewReader(strings.ToLower(fp) + "\n")
	if _, code, err := linkAdd([]string{"example", srv.URL, "--code", "K7Q4-M2XD"}, typed, io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link add = %d, %v", code, err)
	}
	pin, err := linkio.LoadPin(stateDir, "example")
	if err != nil || pin.ServerID != "srv_example" || pin.URL != "wss://link.example.test/api/v1/link" {
		t.Fatalf("pin %+v, %v", pin, err)
	}
	if pin.ToolProfiles == nil || !slices.Equal(*pin.ToolProfiles, []string{"read"}) {
		t.Fatalf("pinned tool profiles %v, want [read]", pin.ToolProfiles)
	}
	if started != machine {
		t.Fatalf("endpoint started for %q, want the machine root %q", started, machine)
	}
	keys, err := linkio.LoadConsentKeys(stateDir, "example")
	if err != nil || len(keys) != 1 || keys[0] != ck {
		t.Fatalf("consent keys %+v, %v", keys, err)
	}
	mf, err := manifest.Load(manifest.DefaultPath(stateDir))
	if err != nil || len(mf.Links) != 1 || mf.Links[0].Name != "example" {
		t.Fatalf("manifest links %+v, %v", mf.Links, err)
	}

	// attach --self --link example, in a session with its own AMQ root.
	t.Setenv("AM_ROOT", t.TempDir())
	c := addCommon(flag.NewFlagSet("attach", flag.ContinueOnError))
	root, err := linkAttachRoot(c, "example", registry.Candidate{Kind: "claude", Target: "claude-1"}, "session-1")
	if err != nil || root != machine {
		t.Fatalf("link root = %q, %v; want the machine root %q", root, err, machine)
	}
	if err := shareWithLink(filepath.Join(root, stateDirName), "example", manifest.LinkShare{Binding: "claude-1", Consent: "passkey", Tools: "read"}); err != nil {
		t.Fatal(err)
	}
	if mf, err := manifest.Load(manifest.DefaultPath(stateDir)); err != nil || len(mf.Links[0].Shares) != 1 {
		t.Fatalf("manifest links %+v, %v; want the share on the machine root's link", mf.Links, err)
	}
	if err := checkToolProfile(pin, "example", "read"); err != nil {
		t.Fatalf("--tools read = %v, want accepted", err)
	}
	if err := checkToolProfile(pin, "example", "write"); err == nil || !strings.Contains(err.Error(), "read") {
		t.Fatalf("--tools write = %v, want a refusal that names read", err)
	}
}

// Regression (#1026 review B1): after the server revoked the device (close
// 4010), the endpoint retired the sink and deleted the link dir, so `link
// remove` said "no link" and the manifest kept the dead link forever. Now
// `link status` shows the link as retired, and `link remove` drops it.
func TestLinkRemoveAfterServerRevoke(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, stateDirName)
	key, err := linkio.MintDeviceKey(stateDir, "example")
	if err != nil {
		t.Fatal(err)
	}
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link"}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}
	if _, err := linkio.Retire(stateDir, "example"); err != nil { // what close 4010 does
		t.Fatal(err)
	}
	out, _, err := linkStatus([]string{"--root", root}, &jsonProbe{})
	st, _ := out.(linkStatusOut)
	if err != nil || len(st.Links) != 1 || st.Links[0].Status.State != "retired" || st.Links[0].Sink != key.Host() {
		t.Fatalf("link status = %+v, %v; want the link shown retired with its sink", out, err)
	}
	if _, code, err := linkRemove([]string{"--root", root, "example"}, io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link remove = %d, %v", code, err)
	}
	if got, err := manifest.Load(manifest.DefaultPath(stateDir)); err != nil || len(got.Links) != 0 {
		t.Fatalf("manifest links %+v, %v; want none", got.Links, err)
	}
}

// Sharing a session with a link puts its share, with consent and tools, on
// that link in the manifest; sharing it again replaces the share. (attach
// --self --link needs a live harness session to resolve, so this drives the
// manifest step it ends with.)
func TestShareWithLinkRecordsTheShare(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), stateDirName)
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link"}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}
	if err := shareWithLink(stateDir, "example", manifest.LinkShare{Binding: "pi-demo", Consent: "passkey", Tools: "read"}); err != nil {
		t.Fatal(err)
	}
	if err := shareWithLink(stateDir, "example", manifest.LinkShare{Binding: "pi-demo", Consent: "local"}); err != nil {
		t.Fatal(err)
	}
	got, err := manifest.Load(manifest.DefaultPath(stateDir))
	if err != nil || len(got.Links[0].Shares) != 1 || got.Links[0].Shares[0] != (manifest.LinkShare{Binding: "pi-demo", Consent: "local"}) {
		t.Fatalf("shares %+v, %v; want the one replaced share", got.Links, err)
	}
	if err := shareWithLink(stateDir, "other", manifest.LinkShare{Binding: "pi-demo", Consent: "passkey"}); err == nil {
		t.Fatal("sharing with an unknown link succeeded")
	}
}

// link keys add accepts one more consent passkey: the device redeems the
// code with its signature over the pinned server id, and the key is kept only
// when the user types its fingerprint.
func TestLinkKeysAddAcceptsTheTypedKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // link add checks the machine root and AM_ROOT for the name
	t.Setenv("AM_ROOT", "")
	first := linkio.ConsentKey{CredentialID: "C32Z2-E6ARE-BkrOVOybpw", SPKI: "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE", Alg: -7,
		RPID: "sign.example.test", Origin: "https://sign.example.test"}
	second := first
	second.CredentialID, second.Alg = "D43a3-F7BSF-ClsPWPzcqx", -8
	next := second
	redeem := func(ck *linkio.ConsentKey) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req redeemRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			spki, _ := base64.RawURLEncoding.DecodeString(req.DeviceKey)
			pub, err := x509.ParsePKIXPublicKey(spki)
			sig, _ := base64.RawURLEncoding.DecodeString(req.Signature)
			if err != nil || !ed25519.Verify(pub.(ed25519.PublicKey), linkio.RedeemMessage("srv_example", req.Code, req.TS), sig) {
				http.Error(w, "bad redeem", http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(redeemReply{DeviceID: linkio.HostOf(spki), ServerID: "srv_example", User: "Example User", ConsentKeys: []linkio.ConsentKey{*ck}})
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/link/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(linkInfo{ServerID: "srv_example", LinkURL: "wss://link.example.test/api/v1/link"})
	})
	mux.HandleFunc("POST /api/v1/link/redeem", redeem(&first))
	mux.HandleFunc("POST /api/v1/link/consent-keys/redeem", redeem(&next))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	root := mkQueue(t, t.TempDir())
	fp1, _ := linkio.Fingerprint(first)
	if _, code, err := linkAdd([]string{"--root", root, "example", srv.URL, "--code", "K7Q4-M2XD"}, strings.NewReader(fp1+"\n"), io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link add = %d, %v", code, err)
	}
	fp2, _ := linkio.Fingerprint(second)
	if _, code, err := linkKeysAdd([]string{"--root", root, "example", "--code", "P9R2-X4KD"}, strings.NewReader(fp2+"\n"), io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link keys add = %d, %v", code, err)
	}
	keys, err := linkio.LoadConsentKeys(filepath.Join(root, stateDirName), "example")
	if err != nil || len(keys) != 2 || keys[1] != second {
		t.Fatalf("consent keys %+v, %v; want the first and the added one", keys, err)
	}
	// A key for another signing origin is refused even with its fingerprint.
	next.CredentialID, next.Origin, next.RPID = "E54b4-G8CTG-DmtQXQadry", "https://other.example.test", "other.example.test"
	fp3, _ := linkio.Fingerprint(next)
	if _, _, err := linkKeysAdd([]string{"--root", root, "example", "--code", "Q1S3-Y5LE"}, strings.NewReader(fp3+"\n"), io.Discard, &jsonProbe{}); err == nil {
		t.Fatal("a key for another origin was accepted")
	}
}

// Regression (compat pass, ruling rr): an endpoint older than links, still
// running after an upgrade, would register an attach and rewrite the
// manifest without the links block. link add and attach --link refuse while
// one runs, and pass once the running endpoint serves links.
func TestLinkRefusesAnOlderRunningEndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // link add checks the machine root and AM_ROOT for the name
	t.Setenv("AM_ROOT", "")
	root := mkQueue(t, testenv.ShortSocketDir(t, "aro"))
	stateDir := filepath.Join(root, stateDirName)
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := requireLinkEndpoint(stateDir); err != nil {
		t.Fatalf("no endpoint running = %v, want ok", err)
	}
	l, err := net.Listen("unix", manifest.EndpointSocketPath(stateDir))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	go func() { // an endpoint that predates the features question
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = bufio.NewReader(c).ReadBytes('\n')
			_, _ = c.Write([]byte(`{"error":{"code":"invalid","message":"request carries neither command nor wait"}}` + "\n"))
			_ = c.Close()
		}
	}()
	err = requireLinkEndpoint(stateDir)
	if err == nil || !strings.Contains(err.Error(), "restart amq-remote up first") {
		t.Fatalf("older endpoint = %v, want the restart refusal", err)
	}
	_, _, err = linkAdd([]string{"--root", root, "example", "https://link.example.test", "--code", "K7Q4-M2XD"}, strings.NewReader(""), io.Discard, &jsonProbe{})
	if err == nil || !strings.Contains(err.Error(), "restart amq-remote up first") {
		t.Fatalf("link add with an older endpoint = %v, want the restart refusal", err)
	}
}

// Regression (merged-code e2e finding 2): when the shared session's native
// session changed (a pi /new or reload), the share silently dropped off the
// link and `link status` said nothing. It now names the state and the fix.
func TestLinkStatusNamesAShareWhoseSessionChanged(t *testing.T) {
	// A unit test of linkShareState, not of the link status row. The root is
	// short (os.MkdirTemp("")) because the endpoint's unix socket lives under
	// it and macOS caps socket paths at 104 bytes.
	root := testenv.ShortSocketDir(t, "arsc")
	bindDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(binding.EnvPath, filepath.Join(bindDir, "remote", "binding.json"))
	stateDir := filepath.Join(root, stateDirName)
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ep := core.New(core.Config{Store: store})
	t.Cleanup(func() { _ = ep.Close() })
	ep.Register(fake.New("fake", "e_1")) // its native session is "fake"
	srv, err := ipc.Listen(stateDir, ep)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Serve(ctx) }()
	for name, native := range map[string]string{"now": "fake", "old": "an-earlier-session"} {
		if err := binding.WriteNamed(binding.Binding{Root: root, Target: "fake", NativeSession: native, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	natives := &nativeProbe{stateDir: stateDir}
	if got := linkShareState(root, natives, "now"); got != "shared" {
		t.Fatalf("current session = %q, want shared", got)
	}
	if got := linkShareState(root, natives, "old"); !strings.HasPrefix(got, "session changed") {
		t.Fatalf("changed session = %q, want 'session changed: ...'", got)
	}
}

// agent-message-queue-611.67: link keys add wrote back the key list it read
// before the redeem call and the typed fingerprint, so a key the endpoint
// dropped on the server's key_revoked meanwhile was back on disk, trusted
// again after a restart. The redeem call is the window, so the test runs it
// against a loopback server, as linking does.
func TestLinkKeysAddKeepsAKeyDroppedDuringRedeem(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AM_ROOT", "")
	first := linkio.ConsentKey{CredentialID: "C32Z2-E6ARE-BkrOVOybpw", SPKI: "MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE", Alg: -7,
		RPID: "sign.example.test", Origin: "https://sign.example.test"}
	second := first
	second.CredentialID, second.Alg = "D43a3-F7BSF-ClsPWPzcqx", -8
	root := mkQueue(t, t.TempDir())
	stateDir := filepath.Join(root, stateDirName)
	dropDuringRedeem := false
	redeem := func(ck linkio.ConsentKey) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var req redeemRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			spki, _ := base64.RawURLEncoding.DecodeString(req.DeviceKey)
			if dropDuringRedeem {
				// What the endpoint's revoke worker does on key_revoked.
				if dropped, err := linkio.DropConsentKey(stateDir, "example", first.CredentialID); err != nil || !dropped {
					t.Errorf("drop = %v, %v", dropped, err)
				}
			}
			_ = json.NewEncoder(w).Encode(redeemReply{DeviceID: linkio.HostOf(spki), ServerID: "srv_example", User: "U", ConsentKeys: []linkio.ConsentKey{ck}})
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/link/info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(linkInfo{ServerID: "srv_example", LinkURL: "wss://link.example.test/api/v1/link"})
	})
	mux.HandleFunc("POST /api/v1/link/redeem", redeem(first))
	mux.HandleFunc("POST /api/v1/link/consent-keys/redeem", redeem(second))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	fp1, _ := linkio.Fingerprint(first)
	if _, code, err := linkAdd([]string{"--root", root, "example", srv.URL, "--code", "K7Q4-M2XD"}, strings.NewReader(fp1+"\n"), io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link add = %d, %v", code, err)
	}
	dropDuringRedeem = true
	fp2, _ := linkio.Fingerprint(second)
	if _, code, err := linkKeysAdd([]string{"--root", root, "example", "--code", "P9R2-X4KD"}, strings.NewReader(fp2+"\n"), io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link keys add = %d, %v", code, err)
	}
	keys, _ := linkio.LoadConsentKeys(stateDir, "example")
	if len(keys) != 1 || keys[0].CredentialID != second.CredentialID {
		t.Errorf("consent keys on disk = %+v, want only the added key", keys)
	}
}

// nativeTestTarget reports its own native session while the fake supplies
// the rest of the attachment behavior.
type nativeTestTarget struct {
	*fake.Runtime
	session string
}

func (n nativeTestTarget) NativeSessionID() string { return n.session }

// restoreLinkTestBinding writes one pi binding and its live bridge, with
// the holder recorded as ended and the current process running the same
// session again.
func restoreLinkTestBinding(t *testing.T, now time.Time) (binding.Binding, *linkSet) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := canonicalTempDir(t)
	t.Setenv(binding.EnvPath, filepath.Join(root, "binding.json"))
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	ended := self
	ended.ProcessStart += "e"
	b := binding.Binding{Root: root, Target: "pi:chat", NativeSession: "pi-session-1", Harness: "pi", Holder: ended,
		Seat: binding.Seat{Root: root, Handle: "chat"}, Name: "pi-chat"}
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "agents", "chat", "extensions", "pi-bridge")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	live := fmt.Sprintf(`{"protocol":"amq:pi-bridge:v1","live":true,"at":%q,"pid":%d,"bridge_revision":4,"session_id":"pi-session-1"}`, now.Format(time.RFC3339Nano), os.Getpid())
	if err := os.WriteFile(filepath.Join(dir, "bridge.liveness"), []byte(live), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, "bridge.liveness"), now, now); err != nil {
		t.Fatal(err)
	}
	store, err := requests.Open(filepath.Join(root, stateDirName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ep := core.New(core.Config{Store: store})
	t.Cleanup(func() { _ = ep.Close() })
	ep.Register(fake.New("pi:chat", "pi-session-1"))
	ls := &linkSet{root: root, ep: ep, running: map[string]*linkRun{}}
	ls.running["link"] = &linkRun{link: manifest.Link{Name: "link", Shares: []manifest.LinkShare{{Binding: "pi-chat"}}}}
	return b, ls
}

// A live holder whose endpoint reports another native session brings its
// share to that session without another attach command.
func TestLinkRestoreFollowsChangedSessionInLiveHolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := canonicalTempDir(t)
	t.Setenv(binding.EnvPath, filepath.Join(root, "binding.json"))
	self, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	b := binding.Binding{Root: root, Target: "pi:chat", NativeSession: "pi:chat", Harness: "pi", Holder: self, Name: "pi-chat"}
	if err := binding.WriteNamed(b); err != nil {
		t.Fatal(err)
	}
	store, err := requests.Open(filepath.Join(root, stateDirName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	ep := core.New(core.Config{Store: store})
	defer func() { _ = ep.Close() }()
	ep.Register(nativeTestTarget{Runtime: fake.New("pi:chat", "pi-session-1"), session: "new-session"})
	ls := &linkSet{root: root, ep: ep, running: map[string]*linkRun{"link": {link: manifest.Link{Shares: []manifest.LinkShare{{Binding: "pi-chat"}}}}}}
	ls.restore(time.Now())
	got, err := binding.ReadNamed("pi-chat")
	if err != nil || got.NativeSession != "new-session" {
		t.Fatalf("binding = %+v, %v; want the endpoint's new session", got, err)
	}
}

// An ended share is written back when the seat's live pi bridge proves that
// the current process runs the session the binding recorded.
func TestLinkRestoreRevivesResumedPiSession(t *testing.T) {
	now := time.Now()
	b, ls := restoreLinkTestBinding(t, now)
	if _, err := binding.Retire(binding.RemovedEnded, func(got binding.Binding) bool { return got.Name == b.Name }); err != nil {
		t.Fatal(err)
	}
	ls.restore(now)
	got, err := binding.ReadNamed(b.Name)
	if err != nil || got.NativeSession != b.NativeSession || got.Holder.PID != os.Getpid() || got.Removed != "" {
		t.Fatalf("restored binding = %+v, %v", got, err)
	}
}

// An owner's detached tombstone prevents the same live proof from bringing
// its share back.
func TestLinkRestoreLeavesDetachedShareOff(t *testing.T) {
	now := time.Now()
	b, ls := restoreLinkTestBinding(t, now)
	if _, _, err := binding.Detach(func(got binding.Binding) bool { return got.Name == b.Name }, nil); err != nil {
		t.Fatal(err)
	}
	ls.restore(now)
	if _, err := binding.ReadNamed(b.Name); !errors.Is(err, binding.ErrNone) {
		t.Fatalf("detached binding came back: %v", err)
	}
}

// agent-message-queue-611.67: a deleted links manifest, which a restart reads
// as no links, left the running endpoint dialing its links.
func TestLinkTickStopsLinksWhenTheManifestIsDeleted(t *testing.T) {
	root := canonicalTempDir(t)
	stateDir := filepath.Join(root, stateDirName)
	if _, err := linkio.MintDeviceKey(stateDir, "example"); err != nil {
		t.Fatal(err)
	}
	if err := linkio.WritePin(stateDir, "example", linkio.Pin{ServerID: "srv_example"}); err != nil {
		t.Fatal(err)
	}
	mfPath := manifest.DefaultPath(stateDir)
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://127.0.0.1:1/link"}}}
	if err := manifest.Write(mfPath, mf); err != nil {
		t.Fatal(err)
	}
	ls := newLinkSet(root, stateDir, mfPath, "test", io.Discard)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ls.start(ctx, nil, mf)
	if len(ls.running) != 1 {
		t.Fatalf("setup: running %d links", len(ls.running))
	}
	if err := os.Remove(mfPath); err != nil {
		t.Fatal(err)
	}
	ls.tick()
	if n := len(ls.running); n != 0 {
		t.Errorf("manifest deleted; %d link(s) still running after tick", n)
	}
}

// With no endpoint running, `link status` reports a link offline even when
// the last status.json said online, and keeps its last ping (audit 2026-11-10).
func TestLinkStatusOfflineWithoutEndpoint(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	stateDir := filepath.Join(root, stateDirName)
	if _, err := linkio.MintDeviceKey(stateDir, "example"); err != nil {
		t.Fatal(err)
	}
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link"}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}
	ping := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	data, _ := json.Marshal(linkio.Status{State: "online", LastPing: ping})
	if err := os.WriteFile(filepath.Join(linkio.LinkDir(stateDir, "example"), "status.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := linkStatus([]string{"--root", root}, &jsonProbe{})
	st, _ := out.(linkStatusOut)
	if err != nil || len(st.Links) != 1 || st.Links[0].Status.State != "offline" || !st.Links[0].Status.LastPing.Equal(ping) {
		t.Fatalf("link status = %+v, %v; want offline with the stored last ping", out, err)
	}
}

// A status.json left in a link dir without a device key never hides "not
// linked" (audit 2026-11-10).
func TestLinkStatusIgnoresStaleStatusOfAnUnlinkedLink(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	stateDir := filepath.Join(root, stateDirName)
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link"}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}
	dir := linkio.LinkDir(stateDir, "example")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(linkio.Status{State: "online"})
	if err := os.WriteFile(filepath.Join(dir, "status.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	out, _, err := linkStatus([]string{"--root", root}, &jsonProbe{})
	st, _ := out.(linkStatusOut)
	if err != nil || len(st.Links) != 1 || st.Links[0].Status.State != "not linked" {
		t.Fatalf("link status = %+v, %v; want not linked", out, err)
	}
}

// A share of a session that reports no project names the binding's working
// directory.
func TestLinkShareProjectIsTheBindingsCwd(t *testing.T) {
	root := canonicalTempDir(t)
	stateDir := filepath.Join(root, stateDirName)
	store, err := requests.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	es := core.New(core.Config{Store: store})
	defer func() { _ = es.Close() }()
	nb := binding.Binding{Root: root, Target: "t1", NativeSession: "t1", Cwd: "/work/proj", Name: "p1"}
	if err := binding.WriteNamed(nb); err != nil {
		t.Fatal(err)
	}
	ls := &linkSet{root: root, stateDir: stateDir, ep: es, running: map[string]*linkRun{}, stderr: io.Discard}
	ls.running["ex"] = &linkRun{link: manifest.Link{Name: "ex", Shares: []manifest.LinkShare{{Binding: "p1"}}}}
	ls.ep.Register(fake.New("t1", "e_1"))
	out := ls.bindings(ls.running["ex"], linkio.Pin{DeviceName: "dev"})
	if len(out) != 1 || out[0].Labels.Project != "/work/proj" {
		t.Fatalf("labels = %+v; want Project=/work/proj", out)
	}
}

func TestLinkHelpPrintsUsage(t *testing.T) {
	for _, argv := range [][]string{{"--help"}, {"-h"}} {
		var out strings.Builder
		res, code, err := link(argv, strings.NewReader(""), &out, nil)
		if res != nil || code != 0 || err != nil {
			t.Fatalf("link %v = (%v, %d, %v)", argv, res, code, err)
		}
		if !strings.Contains(out.String(), linkUsage) {
			t.Fatalf("link %v does not print the link usage:\n%s", argv, out.String())
		}
	}
}

// link grant revoke ends the stored grant with a new generation, and link
// status then lists no grant for the link.
func TestLinkGrantRevokeEndsTheStoredGrant(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	stateDir := filepath.Join(root, stateDirName)
	if _, err := linkio.MintDeviceKey(stateDir, "example"); err != nil {
		t.Fatal(err)
	}
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link"}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}
	gen, err := linkio.EnsureGeneration(stateDir, "example", "pi-demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := linkio.StoreGrant(stateDir, "example", linkio.StoredGrant{
		GrantID: "6f1c2a3b-4d5e-4f60-8a71-92b3c4d5e6f7", Binding: "pi-demo", Generation: gen, NotAfter: "2026-10-09T22:10:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	status := func() []linkGrantRow {
		out, _, err := linkStatus([]string{"--root", root}, &jsonProbe{})
		st, _ := out.(linkStatusOut)
		if err != nil || len(st.Links) != 1 {
			t.Fatalf("link status = %+v, %v", out, err)
		}
		return st.Links[0].Grants
	}
	if g := status(); len(g) != 1 || g[0].Binding != "pi-demo" {
		t.Fatalf("link status grants = %+v; want the stored grant", g)
	}

	out, code, err := link([]string{"grant", "revoke", "--root", root, "--json", "example"}, strings.NewReader(""), io.Discard, &jsonProbe{})
	if err != nil || code != 0 || !reflect.DeepEqual(out, map[string]any{"link": "example", "revoked": []string{"pi-demo"}}) {
		t.Fatalf("link grant revoke = %v, %d, %v; want pi-demo revoked", out, code, err)
	}
	grants, err := linkio.LoadGrants(stateDir, "example")
	if rec := grants["pi-demo"]; err != nil || rec.Generation == "" || rec.Generation == gen || rec.Grant != nil {
		t.Fatalf("pi-demo after revoke = %+v, %v; want a new generation and no grant", rec, err)
	}
	if g := status(); len(g) != 0 {
		t.Fatalf("link status grants = %+v after revoke; want none", g)
	}
}

// In the live run of 2026-11-24 an ended attachment still read as a live
// grant in text and JSON status. Unless its share is attached, it runs nothing.
func TestLinkGrantStatusCallsAnEndedAttachmentNotServing(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	stateDir := filepath.Join(root, stateDirName)
	if _, err := linkio.MintDeviceKey(stateDir, "example"); err != nil {
		t.Fatal(err)
	}
	mf := manifest.File{SchemaVersion: manifest.RelaySchemaVersion, Layer: manifest.Layer,
		Links: []manifest.Link{{Name: "example", URL: "wss://link.example.test/link",
			Shares: []manifest.LinkShare{{Binding: "claude-68289", Consent: "passkey"}}}}}
	if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
		t.Fatal(err)
	}
	gen, err := linkio.EnsureGeneration(stateDir, "example", "claude-68289")
	if err != nil {
		t.Fatal(err)
	}
	if err := linkio.StoreGrant(stateDir, "example", linkio.StoredGrant{
		GrantID: "6f1c2a3b-4d5e-4f60-8a71-92b3c4d5e6f7", Binding: "claude-68289", Generation: gen, NotAfter: "2026-10-09T22:10:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	out, _, err := linkStatus([]string{"--root", root}, &jsonProbe{})
	if err != nil {
		t.Fatal(err)
	}
	st := out.(linkStatusOut)
	grant := st.Links[0].Grants[0]
	if grant.Attached {
		t.Fatalf("stored grant on an ended attachment = %+v", grant)
	}
	encoded, err := json.Marshal(grant)
	if err != nil || !strings.Contains(string(encoded), `"attached":false`) {
		t.Fatalf("JSON grant = %s, %v; want attached false", encoded, err)
	}
	var text strings.Builder
	printLinkStatus(&text, st)
	if !strings.Contains(text.String(), "(its session is not attached; it serves no task until the session is back)") {
		t.Fatalf("status text = %s", text.String())
	}
}

// Regression (agent-message-queue-5twy5): adding a second link next to an
// existing link with an events block must succeed and preserve schema_version 3.
func TestLinkAddPreservesEventsSchemaVersion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AM_ROOT", "")
	prevStart := startEndpoint
	startEndpoint = func(_, _ string) error { return nil }
	t.Cleanup(func() { startEndpoint = prevStart })

	root := mkQueue(t, t.TempDir())
	stateDir := filepath.Join(root, stateDirName)
	initial := manifest.File{
		SchemaVersion: manifest.LinkEventsConfigVersion,
		Layer:         manifest.Layer,
		Links: []manifest.Link{{
			Name:   "first",
			URL:    "wss://first.example.test/api/v1/link",
			Shares: []manifest.LinkShare{},
			Events: &manifest.LinkEvents{
				Enabled:       true,
				Subscriptions: []manifest.EventSubscription{{To: []string{"alice"}}},
			},
		}},
	}
	if err := manifest.Write(manifest.DefaultPath(stateDir), initial); err != nil {
		t.Fatal(err)
	}

	srv, _, fp := newTestLinkAddServer(t, linkInfo{
		ServerID: "srv_second",
		LinkURL:  "wss://second.example.test/api/v1/link",
	})

	if _, code, err := linkAdd([]string{"--root", root, "second", srv.URL, "--code", "K7Q4-M2XD"}, strings.NewReader(fp+"\n"), io.Discard, &jsonProbe{}); err != nil || code != 0 {
		t.Fatalf("link add = %d, %v", code, err)
	}
	got, err := manifest.Load(manifest.DefaultPath(stateDir))
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	if got.SchemaVersion != manifest.LinkEventsConfigVersion {
		t.Fatalf("schema_version = %d, want %d", got.SchemaVersion, manifest.LinkEventsConfigVersion)
	}
	if len(got.Links) != 2 || got.Links[0].Name != "first" || got.Links[0].Events == nil || !got.Links[0].Events.Enabled || got.Links[1].Name != "second" {
		t.Fatalf("manifest links = %+v; want first (with events) and second", got.Links)
	}
}

// Regression (agent-message-queue-5twy5): link add must refuse an unreadable
// manifest or an unacquirable manifest lock before redeeming the one-time code.
func TestLinkAddRefusesUnreadableManifestBeforeRedeem(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(t *testing.T, stateDir string)
		wantInErr string
	}{
		{
			name: "corrupt manifest",
			setup: func(t *testing.T, stateDir string) {
				if err := os.MkdirAll(stateDir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(manifest.DefaultPath(stateDir), []byte("{corrupt manifest"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "blocked manifest lock",
			setup: func(t *testing.T, stateDir string) {
				mf := manifest.File{SchemaVersion: manifest.SchemaVersion, Layer: manifest.Layer}
				if err := manifest.Write(manifest.DefaultPath(stateDir), mf); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(manifest.DefaultPath(stateDir)+".lock", 0o700); err != nil {
					t.Fatal(err)
				}
			},
			wantInErr: "open lock file",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("AM_ROOT", "")
			prevStart := startEndpoint
			startEndpoint = func(_, _ string) error { return nil }
			t.Cleanup(func() { startEndpoint = prevStart })

			root := mkQueue(t, t.TempDir())
			stateDir := filepath.Join(root, stateDirName)
			tc.setup(t, stateDir)

			var redeemCalls atomic.Int32
			mux := http.NewServeMux()
			mux.HandleFunc("GET /api/v1/link/info", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(linkInfo{
					ServerID: "srv_example",
					LinkURL:  "wss://link.example.test/api/v1/link",
				})
			})
			mux.HandleFunc("POST /api/v1/link/redeem", func(w http.ResponseWriter, _ *http.Request) {
				redeemCalls.Add(1)
				http.Error(w, "should not redeem", http.StatusInternalServerError)
			})
			srv := httptest.NewServer(mux)
			defer srv.Close()

			_, _, err := linkAdd([]string{"--root", root, "example", srv.URL, "--code", "K7Q4-M2XD"}, strings.NewReader(""), io.Discard, &jsonProbe{})
			if err == nil {
				t.Fatalf("link add succeeded for %s, want error", tc.name)
			}
			if tc.wantInErr != "" && (!strings.Contains(err.Error(), tc.wantInErr) || !strings.Contains(err.Error(), "manifest.json.lock")) {
				t.Fatalf("link add error = %v, want lock open failure for manifest.json.lock", err)
			}
			if got := redeemCalls.Load(); got != 0 {
				t.Fatalf("redeem calls = %d, want 0", got)
			}
		})
	}
}
