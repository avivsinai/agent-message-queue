//go:build darwin || linux

package linkio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// A failed removal must remain pending until the key is durably absent.
func TestConsentRemovalRetriesAfterAWriteFailure(t *testing.T) {
	_, key := goldenView(t)
	stateDir := newConsentFixture(t, key)
	fs, clk := newFakeServer(t), newClock()
	fixture := &consentRemovalFixture{t: t, dir: stateDir, failWrites: 2}
	c, _ := startCarrier(t, fs, clk, func(cfg *Config) {
		consentFileFixture(cfg, stateDir)
		cfg.ConsentKeyRevoked = fixture.drop
		cfg.Logf = fixture.logf
	})
	fixture.carrier = c
	gen := fs.waitWelcome()
	waitOnline(t, c)
	fs.send(Frame{Schema: SchemaFrame, ID: "m_k1", Gen: gen, Body: mustJSON(keyRevokedBody{
		Schema: SchemaKeyRevoked, CredentialID: key.CredentialID,
	})})
	first := fixture.waitPending(t, key.CredentialID, time.Second, 1)
	if first.nextAt.Sub(clk.now()) != time.Second {
		t.Fatalf("first retry delay = %v, want 1s", first.nextAt.Sub(clk.now()))
	}
	if busy, what := c.Busy(); !busy || what != "a consent removal that is not yet written" {
		t.Fatalf("failed removal Busy() = %t, %q", busy, what)
	}
	if c.ConsentLive(key.CredentialID) {
		t.Fatal("the key became trusted again while its removal was pending")
	}
	clk.advance(time.Second)
	c.revokeWake <- struct{}{}
	second := fixture.waitPending(t, key.CredentialID, 2*time.Second, 2)
	if second.nextAt.Sub(first.nextAt) != 2*time.Second {
		t.Fatalf("second retry delay = %v, want 2s", second.nextAt.Sub(first.nextAt))
	}
	if got := fixture.retryLogs(); got != 1 {
		t.Fatalf("logs contain %d identical removal failures, want one; logs=%q", got, fixture.logs)
	}
	allowConsentWrites(t, stateDir)
	clk.advance(2 * time.Second)
	c.revokeWake <- struct{}{}
	waitConsentDeleted(t, c, key.CredentialID)
	if fixture.attempts.Load() != 3 {
		t.Fatalf("disk delete attempts = %d, want 3", fixture.attempts.Load())
	}
	fresh, _ := startCarrier(t, newFakeServer(t), clk, func(cfg *Config) {
		consentFileFixture(cfg, stateDir)
	})
	if fresh.ConsentLive(key.CredentialID) {
		t.Fatal("the consent key is trusted again after restart")
	}
}

func TestConsentRemovalCompletesOnShutdown(t *testing.T) {
	_, key := goldenView(t)
	stateDir := newConsentFixture(t, key)
	fs, clk := newFakeServer(t), newClock()
	fixture := &consentRemovalFixture{t: t, dir: stateDir, failWrites: 1}
	c, stop, cancel, done := startCarrierForShutdown(t, fs, clk, func(cfg *Config) {
		consentFileFixture(cfg, stateDir)
		cfg.ConsentKeyRevoked = fixture.drop
	})
	fixture.carrier = c
	defer stop()
	gen := fs.waitWelcome()
	waitOnline(t, c)
	fs.send(Frame{Schema: SchemaFrame, ID: "m_stop", Gen: gen, Body: mustJSON(keyRevokedBody{
		Schema: SchemaKeyRevoked, CredentialID: key.CredentialID,
	})})
	fixture.waitPending(t, key.CredentialID, time.Second, 1)
	allowConsentWrites(t, stateDir)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the carrier did not join its stop-time removal")
	}
	if got := fixture.attempts.Load(); got != 2 {
		t.Fatalf("stop attempted the failed removal %d times, want exactly 2", got)
	}
	if keys, err := LoadConsentKeys(stateDir, "example"); err != nil || len(keys) != 0 {
		t.Fatalf("stop left consent keys: %v, %v", keys, err)
	}
	fresh, _ := startCarrier(t, newFakeServer(t), clk, func(cfg *Config) {
		consentFileFixture(cfg, stateDir)
	})
	if fresh.ConsentLive(key.CredentialID) {
		t.Fatal("the consent key is trusted again after the stopped carrier restarted")
	}
}

type consentRemovalFixture struct {
	t          *testing.T
	dir        string
	carrier    *Carrier
	failWrites int32
	attempts   atomic.Int32
	mu         sync.Mutex
	logs       []string
}

func (f *consentRemovalFixture) drop(id string) error {
	_, err := DropConsentKey(f.dir, "example", id)
	attempt := f.attempts.Add(1)
	if f.carrier != nil {
		f.carrier.RefreshConsentKeys()
		f.carrier.RefreshGrants()
	}
	if attempt <= f.failWrites {
		if err == nil {
			f.t.Error("removal unexpectedly deleted the on-disk key during failure injection")
		}
		// Filesystem temporary names differ on every failed write; the
		// callback supplies one stable write-failure text for log de-duplication.
		return errors.New("consent write: permission denied")
	}
	return err
}

func (f *consentRemovalFixture) logf(message string, args ...any) {
	f.mu.Lock()
	f.logs = append(f.logs, fmt.Sprintf(message, args...))
	f.mu.Unlock()
}

func (f *consentRemovalFixture) retryLogs() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, line := range f.logs {
		if strings.Contains(line, "will retry") {
			n++
		}
	}
	return n
}

func (f *consentRemovalFixture) waitPending(t *testing.T, id string, backoff time.Duration, attempts int) revokePending {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		f.carrier.mu.Lock()
		pending, exists := f.carrier.revokes[id]
		f.carrier.mu.Unlock()
		if exists && pending.backoff == backoff && pending.nextAt.Equal(f.carrier.cfg.Now().Add(backoff)) && f.attempts.Load() == int32(attempts) {
			return pending
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("removal attempt %d with backoff %v was not recorded", attempts, backoff)
	return revokePending{}
}

func newConsentFixture(t *testing.T, key ConsentKey) string {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root would bypass this temporary directory's write permissions")
	}
	stateDir := t.TempDir()
	if err := WriteConsentKeys(stateDir, "example", []ConsentKey{key}); err != nil {
		t.Fatal(err)
	}
	dir := LinkDir(stateDir, "example")
	if _, err := DropConsentKey(stateDir, "example", "not-present"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return stateDir
}

func allowConsentWrites(t *testing.T, stateDir string) {
	t.Helper()
	if err := os.Chmod(LinkDir(stateDir, "example"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func consentFileFixture(cfg *Config, stateDir string) {
	cfg.ConsentKeys = func() ([]ConsentKey, error) { return LoadConsentKeys(stateDir, "example") }
	cfg.Bindings = func() []Binding { return nil }
}

func waitConsentDeleted(t *testing.T, c *Carrier, credentialID string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		_, pending := c.revokes[credentialID]
		c.mu.Unlock()
		if !pending {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("the failed consent removal did not finish")
}

func startCarrierForShutdown(t *testing.T, fs *fakeServer, clk *clock, tweak func(*Config)) (*Carrier, func(), context.CancelFunc, <-chan struct{}) {
	t.Helper()
	key, err := MintDeviceKey(t.TempDir(), "example")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Name: "example", Pin: Pin{URL: fs.url(), ServerID: testServerID}, StoreID: "st_5d1e0c2a", Key: key,
		Version: "test", Now: clk.now, MinBackoff: time.Millisecond, MaxBackoff: 5 * time.Millisecond, RestartDelay: time.Millisecond,
	}
	tweak(&cfg)
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	var once sync.Once
	return c, func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("carrier did not stop")
			}
		})
	}, cancel, done
}
