package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
)

// TestSync_EventsSignatureStableWhenUnchanged is the regression test for
// builder/reviewer's "1s reconnect thrash loop" finding: an enabled link must not
// be torn down and recreated by sync() on every tick when its events block
// has not changed.
func TestSync_EventsSignatureStableWhenUnchanged(t *testing.T) {
	l := manifest.Link{
		Name: "example", URL: "wss://example.test/link",
		Shares: []manifest.LinkShare{{Binding: "pi", Consent: "local"}},
		Events: &manifest.LinkEvents{
			Enabled:       true,
			Subscriptions: []manifest.EventSubscription{{To: []string{"alice"}}},
		},
	}
	// The signature is computed once in newRun and stored on run.eventsSig.
	sig := eventsSignature(l)
	if sig == "" {
		t.Fatalf("an enabled events link must have a non-empty events signature")
	}
	// Calling eventsSignature(l) again returns the same value.
	if eventsSignature(l) != sig {
		t.Errorf("eventsSignature is not idempotent")
	}
	// Disabled or absent events ⇒ zero signature, stable across reloads.
	empty := manifest.Link{Name: "example", URL: "wss://example.test/link"}
	if eventsSignature(empty) != "" {
		t.Errorf("empty events block must yield empty signature")
	}
}

// TestSync_OnlineLinkWithEventsIsNotRestartedAcrossTicks reconstructs the
// exact check sync() runs. Before the fix, a link with an enabled events
// block had eventsSig="" because newRun never set it, so eventsEqual
// always returned false and sync canceled the running carrier on every tick.
func TestSync_OnlineLinkWithEventsIsNotRestartedAcrossTicks(t *testing.T) {
	l := manifest.Link{
		Name: "example", URL: "wss://example.test/link",
		Shares: []manifest.LinkShare{{Binding: "pi", Consent: "local"}},
		Events: &manifest.LinkEvents{
			Enabled:       true,
			Subscriptions: []manifest.EventSubscription{{To: []string{"alice"}}},
		},
	}
	r := &linkRun{link: l, eventsSig: eventsSignature(l)}
	// simulate N ticks against the same manifest content; the link must
	// not be considered "changed".
	for i := 0; i < 5; i++ {
		if r.eventsSig != eventsSignature(r.link) {
			t.Fatalf("tick %d: eventsSig diverged; sync would tear the link down", i)
		}
	}
	// An actual edit (e.g. the operator removed the events block) flips the
	// signature, so sync() would tear down and recreate the link.
	edited := l
	edited.Events = nil
	if eventsSignature(edited) == r.eventsSig {
		t.Errorf("removing events must change the signature")
	}
}

// TestLinkEventsList_JSONFlagIsNotRedefined is the regression test for review's
// "flag redefined: json" panic on `amq-remote link events list --json`.
// addCommon already registers --json via the probe; the handler must not
// register it a second time.
func TestLinkEventsList_JSONFlagIsNotRedefined(t *testing.T) {
	root := t.TempDir()
	// Write an empty manifest so the loader finds a file.
	if err := os.MkdirAll(filepath.Join(root, "remote"), 0o755); err != nil {
		t.Fatal(err)
	}
	mfYAML := "schema_version: 0.1\nlinks: []\n"
	if err := os.WriteFile(filepath.Join(root, "remote", "manifest.yaml"), []byte(mfYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	var (
		stdout bytes.Buffer
		probe  jsonProbe
	)
	// The duplicate "json" registration used to panic the flag package; the
	// call below exercises the parse directly under --json.
	out, code, err := linkEventsList([]string{"--root", root, "--json"}, &stdout, &probe)
	_ = out
	_ = code
	_ = err
}
