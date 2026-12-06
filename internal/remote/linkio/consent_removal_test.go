package linkio

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// A failed removal must remain pending until the key is durably absent.
func TestConsentRemovalRetriesAfterAWriteFailure(t *testing.T) {
	_, key := goldenView(t)
	stateDir := newConsentFixture(t, key)
	fs, clk := newFakeServer(t), newClock()
	failWrite := &oneWriteFailure{results: make(chan error, 1)}
	c, _ := startCarrier(t, fs, clk, func(cfg *Config) {
		consentFileFixture(cfg, stateDir)
		cfg.ConsentKeyRevoked = func(id string) error { return failWrite.drop(stateDir, id) }
	})
	gen := fs.waitWelcome()
	waitOnline(t, c)
	fs.send(Frame{Schema: SchemaFrame, ID: "m_k1", Gen: gen, Body: mustJSON(keyRevokedBody{
		Schema: SchemaKeyRevoked, CredentialID: key.CredentialID,
	})})
	if err := <-failWrite.results; err == nil {
		t.Fatal("test did not produce a write failure")
	}
	if c.ConsentLive(key.CredentialID) {
		t.Fatal("the key became trusted again while its removal was pending")
	}
	if busy, what := c.Busy(); !busy || what != "a consent removal that is not yet written" {
		t.Fatalf("failed removal Busy() = %t, %q", busy, what)
	}
	c.mu.Lock()
	deadline := c.revokes[key.CredentialID].nextAt
	c.mu.Unlock()
	if deadline.IsZero() {
		t.Fatal("failed removal has no retry deadline")
	}
	clk.advance(deadline.Sub(clk.now()))
	c.revokeWake <- struct{}{}
	waitConsentDeleted(t, c, key.CredentialID)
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
	failWrite := &oneWriteFailure{results: make(chan error, 1)}
	c, stop := startCarrierForShutdown(t, fs, clk, func(cfg *Config) {
		consentFileFixture(cfg, stateDir)
		cfg.ConsentKeyRevoked = func(id string) error { return failWrite.drop(stateDir, id) }
	})
	defer stop()
	c.markRevoked(key.CredentialID)
	c.mu.Lock()
	c.revokes[key.CredentialID] = revokePending{}
	c.mu.Unlock()
	c.revokeWake <- struct{}{}
	if err := <-failWrite.results; err == nil {
		t.Fatal("test did not produce a write failure")
	}
	stop()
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

// oneWriteFailure injects the error DropConsentKey supplies to the callback
// when its disk write fails. No real key or machine state is touched.
type oneWriteFailure struct {
	fail    sync.Once
	results chan error
}

func (f *oneWriteFailure) drop(stateDir, credentialID string) error {
	if err := f.onceFail(); err != nil {
		f.results <- err
		return err
	}
	_, err := DropConsentKey(stateDir, "example", credentialID)
	return err
}

func (f *oneWriteFailure) onceFail() error {
	failed := false
	f.fail.Do(func() { failed = true })
	if !failed {
		return nil
	}
	return errors.New("consent write: input/output error")
}

func newConsentFixture(t *testing.T, key ConsentKey) string {
	t.Helper()
	stateDir := t.TempDir()
	if err := WriteConsentKeys(stateDir, "example", []ConsentKey{key}); err != nil {
		t.Fatal(err)
	}
	return stateDir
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
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the failed consent removal did not finish")
}

func startCarrierForShutdown(t *testing.T, fs *fakeServer, clk *clock, tweak func(*Config)) (*Carrier, func()) {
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
	}
}
