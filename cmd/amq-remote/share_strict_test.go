package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime/pprof"
	"strings"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/relay"
	"github.com/avivsinai/agent-message-queue/internal/relay/relaytest"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/core"
	"github.com/avivsinai/agent-message-queue/internal/remote/manifest"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// 611.30: the strict relay share in one owner step. share prints the
// window, the owner signs it into one bundle, and one share --bundle
// command enrolls it and writes the relay block with the DM binding. serve
// then authenticates and opens the DM surface, and doctor reports no
// relay_auth, dm_surface, or publication failure.
func TestStrictShareBundleEnrollsAndDoctorIsClean(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "extensions", "remote")
	manifestPath := manifest.DefaultPath(stateDir)
	if err := manifest.Write(manifestPath, manifest.File{
		SchemaVersion: manifest.SchemaVersion, Layer: manifest.Layer,
		Adapters: []manifest.Adapter{{Kind: "fake", Target: "fake", Epoch: "e_1"}},
	}); err != nil {
		t.Fatal(err)
	}
	out, _, _ := runShare(t, "--root", root, "--session", "work", "--enable", "buzz-dm")
	body, err := bodykey.Load(filepath.Join(stateDir, "keys", "work", "body.key"))
	if err != nil {
		t.Fatal(err)
	}
	var tags []shareTagFile
	var wire []string
	for kind, conds := range pendingConditions(t, out) {
		tf := shareTagFile{Kind: kind, OwnerPubKey: ownerPubHex, Conditions: conds, Sig: ownerSignFor(t, body.PublicKeyHex(), conds)}
		tags = append(tags, tf)
		if kind == authKind {
			wire = []string{"auth", tf.OwnerPubKey, tf.Conditions, tf.Sig}
		}
	}
	raw, _ := json.Marshal(tags)
	bundle := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(bundle, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	lr, srv, url := relaytest.Start(body.PublicKeyHex(), wire)
	defer srv.Close()

	runShare(t, "--root", root, "--session", "work", "--bundle", bundle, "--target", "fake", "--relay", url,
		"--dm-channel", "dm-1", "--native-session", "thread-1")

	mf, err := manifest.Load(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	want := manifest.Share{Target: "fake", Session: "work", OwnerPubKey: ownerPubHex, DMChannelID: "dm-1", NativeSessionID: "thread-1", Commands: true}
	if mf.Relay == nil || mf.Relay.URL != url || len(mf.Relay.Shares) != 1 || mf.Relay.Shares[0].Target != want.Target ||
		mf.Relay.Shares[0].DMChannelID != want.DMChannelID || mf.Relay.Shares[0].NativeSessionID != want.NativeSessionID || !mf.Relay.Shares[0].Commands {
		t.Fatalf("relay block = %+v, want share %+v", mf.Relay, want)
	}

	// The loopback relay serves no NIP-11 document, so pin its self key the
	// way relay_self does; the relay signs the DM's membership and metadata.
	relayKey := nostr.Generate()
	mf.Relay.Self = nostr.GetPublicKey(relayKey).Hex()
	for _, g := range []struct {
		kind nostr.Kind
		tags nostr.Tags
	}{
		{39000, nostr.Tags{{"private"}, {"t", "dm"}}},
		{39002, nostr.Tags{{"p", ownerPubHex}, {"p", body.PublicKeyHex()}}},
	} {
		evt := nostr.Event{CreatedAt: nostr.Now(), Kind: g.kind, Tags: append(nostr.Tags{{"d", "dm-1"}}, g.tags...)}
		if err := evt.Sign(relayKey); err != nil {
			t.Fatal(err)
		}
		lr.Inject(evt)
	}

	edges := buildDMEdges(root, stateDir, mf.Relay, io.Discard)
	edges.bind(func(cmd *protocol.Command, _ core.Source) (any, error) {
		return protocol.Session{TargetID: "fake", Epoch: "e_1"}, nil
	}, func(string) string { return "thread-1" })
	ctx, cancel := context.WithCancel(context.Background())
	wg := newRelaySet(root, stateDir, "", edges, io.Discard)
	wg.start(ctx, mf.Relay)
	defer func() { cancel(); wg.wait() }()

	var failing []boundaryFailure
	deadline := time.Now().Add(4 * time.Second)
	for {
		report, _, err := doctor([]string{"--root", root})
		if err != nil {
			t.Fatal(err)
		}
		checks := report.(map[string]any)
		doc, _ := checks["relay"].(*relayStatusDoc)
		if doc != nil && len(doc.Shares) == 1 {
			sh := doc.Shares[0]
			if sh.Session == want.Session && sh.State == string(relay.StateAuthenticated) && sh.Commands == "subscription_active" {
				failing = checks["failing"].([]boundaryFailure)
				break
			}
		}
		if time.Now().After(deadline) {
			var stack bytes.Buffer
			if p := pprof.Lookup("goroutine"); p != nil {
				_ = p.WriteTo(&stack, 2)
			}
			t.Fatalf("doctor relay status = %+v, failing = %+v; want authenticated with the DM surface open\n\ngoroutine stacks at timeout:\n%s", doc, checks["failing"], stack.Bytes())
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, f := range failing {
		switch f.Boundary {
		case "relay_auth", "dm_surface", "publication", "body_key", "tag_expiry":
			t.Fatalf("doctor fails %s: %s", f.Boundary, f.Detail)
		}
	}
}

// enrolledStrictShare enrolls session work with the surfaces in enable
// through one signed bundle bound to target fake, as the owner step does.
// It returns the root, the session's key dir, and the relay URL.
func enrolledStrictShare(t *testing.T, enable ...string) (string, string, string) {
	t.Helper()
	root := t.TempDir()
	stateDir := filepath.Join(root, "extensions", "remote")
	if err := manifest.Write(manifest.DefaultPath(stateDir), manifest.File{
		SchemaVersion: manifest.SchemaVersion, Layer: manifest.Layer,
		Adapters: []manifest.Adapter{{Kind: "fake", Target: "fake", Epoch: "e_1"}},
	}); err != nil {
		t.Fatal(err)
	}
	args := []string{"--root", root, "--session", "work"}
	for _, e := range enable {
		args = append(args, "--enable", e)
	}
	out, _, _ := runShare(t, args...)
	keyDir := filepath.Join(stateDir, "keys", "work")
	body, err := bodykey.Load(filepath.Join(keyDir, "body.key"))
	if err != nil {
		t.Fatal(err)
	}
	var tags []shareTagFile
	var wire []string
	for kind, conds := range pendingConditions(t, out) {
		tf := shareTagFile{Kind: kind, OwnerPubKey: ownerPubHex, Conditions: conds, Sig: ownerSignFor(t, body.PublicKeyHex(), conds)}
		tags = append(tags, tf)
		if kind == authKind {
			wire = []string{"auth", tf.OwnerPubKey, tf.Conditions, tf.Sig}
		}
	}
	raw, _ := json.Marshal(tags)
	bundle := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(bundle, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	_, srv, url := relaytest.Start(body.PublicKeyHex(), wire)
	t.Cleanup(srv.Close)
	runShare(t, "--root", root, "--session", "work", "--bundle", bundle, "--target", "fake", "--relay", url)
	return root, keyDir, url
}

// 611.53 (field, 2026-10-04): the owner opens the DM only after the bundle
// is enrolled. The bind's dry-run printed a fresh window to sign, and
// presence had no flag, so the owner hand-edited the manifest. Binding the
// DM channel and presence after enrollment needs no signature and no edit.
func TestShareBindsDMAndPresenceAfterEnrollment(t *testing.T) {
	root, keyDir, url := enrolledStrictShare(t, "buzz-dm", "buzz-profile")
	bind := []string{"--root", root, "--session", "work", "--target", "fake", "--relay", url,
		"--dm-channel", "dm-1", "--native-session", "thread-1", "--presence", "Codex work"}
	preview, _, _ := runShare(t, append(bind, "--dry-run")...)
	if !strings.Contains(preview, "nothing to sign") {
		t.Fatalf("dry-run of a bind = %q, want no window to sign", preview)
	}
	runShare(t, bind...)

	if _, err := os.Stat(filepath.Join(keyDir, "share.pending.json")); !os.IsNotExist(err) {
		t.Fatalf("binding minted a new window to sign (stat err %v)", err)
	}
	mf, err := manifest.Load(manifest.DefaultPath(filepath.Join(root, "extensions", "remote")))
	if err != nil {
		t.Fatal(err)
	}
	sh := mf.Relay.Shares[0]
	if sh.DMChannelID != "dm-1" || sh.NativeSessionID != "thread-1" || !sh.Commands || !sh.Presence || sh.Name != "Codex work" {
		t.Fatalf("share = %+v, want the DM binding and presence as Codex work", sh)
	}
}

// Pro review of #947 r1, P2: presence was bound without the owner's kind 0
// grant, and the dry-run said the enrolled grants covered it.
func TestSharePresenceNeedsTheProfileGrant(t *testing.T) {
	root, _, url := enrolledStrictShare(t, "buzz-dm")
	bind := []string{"--root", root, "--session", "work", "--target", "fake", "--relay", url, "--presence", "Codex work"}
	for _, args := range [][]string{append(bind, "--dry-run"), bind} {
		if _, stderr, code := runShareLoose(args...); code == 0 || !strings.Contains(stderr, "--enable buzz-profile") {
			t.Fatalf("share %v: exit %d, stderr %q, want a refusal naming --enable buzz-profile", args, code, stderr)
		}
	}
}
