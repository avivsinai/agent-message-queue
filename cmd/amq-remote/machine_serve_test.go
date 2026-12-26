package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fiatjaf.com/nostr"

	"github.com/avivsinai/agent-message-queue/internal/amqhome"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/relay"
	"github.com/avivsinai/agent-message-queue/internal/relay/relaytest"
	"github.com/avivsinai/agent-message-queue/internal/remote/binding"
	"github.com/avivsinai/agent-message-queue/internal/remote/bodykey"
	"github.com/avivsinai/agent-message-queue/internal/remote/machinecred"
)

// enrolledAgent is one enrolled machine credential whose grant names an
// in-process relay.
type enrolledAgent struct {
	relay    *relaytest.Relay
	server   *httptest.Server
	relayKey nostr.SecretKey // the relay's self key, which signs group state
	owner    nostr.SecretKey
	home     string
	agent    string
	holder   launch.HolderIdentity
}

func enrolledMachine(t *testing.T) *enrolledAgent {
	t.Helper()
	if !lock.AdvisoryLockAvailable() {
		t.Skip("no advisory lock on this platform")
	}
	holder, err := launch.HolderOf(os.Getpid())
	if err != nil {
		t.Skip("no process identity on this platform")
	}
	dir := canonicalTempDir(t)
	t.Setenv("HOME", dir)
	t.Setenv(binding.EnvPath, filepath.Join(dir, "remote", "binding.json"))
	home, err := amqhome.EnsureDir()
	if err != nil {
		t.Fatal(err)
	}
	agent, err := machinecred.Mint(home)
	if err != nil {
		t.Fatal(err)
	}
	var owner [32]byte
	owner[31] = 7
	tag, err := bodykey.SignAuthTag(owner, agent, bodykey.MachineConditions(time.Now().Add(time.Hour).Unix()))
	if err != nil {
		t.Fatal(err)
	}
	lr, srv, url := relaytest.Start(agent, []string{"auth", tag.OwnerPubKey, tag.Conditions, tag.SigHex()})
	t.Cleanup(srv.Close)
	f := &enrolledAgent{
		relay:    lr,
		server:   srv,
		relayKey: nostr.Generate(),
		owner:    nostr.SecretKey(owner),
		home:     home,
		agent:    agent,
		holder:   holder,
	}
	if f.owner.Public().Hex() != tag.OwnerPubKey {
		t.Fatal("the owner's signing key is not the grant's owner")
	}
	lr.Self = f.relayKey.Public().Hex()
	grant, err := machinecred.EncodeGrant(agent, url, *tag)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := machinecred.Enroll(home, grant); err != nil {
		t.Fatal(err)
	}
	return f
}

// serveAndBind starts the enrolled agent and waits for its signed channel
// create to reach the authenticated test relay. Unless bindFirst is true,
// the session attaches after startup and exercises discovery on a later pass.
func (f *enrolledAgent) serveAndBind(t *testing.T, name string, bindFirst bool) (*machineSet, *bytes.Buffer, string) {
	t.Helper()
	created := make(chan nostr.Event, 1)
	f.relay.Accepted = func(evt nostr.Event) {
		if evt.Kind == 9007 {
			select {
			case created <- evt:
			default:
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var log bytes.Buffer
	ms := newMachineSet(ctx, &log)
	// Exercise the real route polling, reconnect and replay paths without
	// spending multiple production one-second polls in each real-serve test.
	ms.inboundEvery = 10 * time.Millisecond
	t.Cleanup(ms.close)
	root := ""
	if bindFirst {
		root = f.bind(t, name)
	}
	await(t, ms, "the enrolled machine agent to start", func() bool {
		return ms.run != nil && ms.run.started
	}, &log)
	if !bindFirst {
		root = f.bind(t, name)
	}
	// Run 49005084878 failed before replay. Give the accepted create its own
	// deadline after startup and binding; the machine agent's paced worker
	// discovers the binding without a serve tick.
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	select {
	case evt := <-created:
		if evt.PubKey.Hex() != f.agent || !evt.VerifySignature() {
			t.Fatal("channel create was not signed by the enrolled agent")
		}
	case <-deadline.C:
		t.Fatalf("no channel create at the relay; client status: %+v", ms.run.client.Status())
	}

	// A loaded macOS runner timed out polling the throttled status file.
	// The accepted create establishes authentication. Publish the next
	// eligible status using the clock supplied to the normal serve tick.
	ms.tick(ms.writtenAt.Add(machineStatusEvery))
	statusPath := filepath.Join(f.home, "remote", "machine", f.agent, machineStatusFile)
	raw, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var st machineStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if st.State != "serving" || st.RelayState != string(relay.StateAuthenticated) {
		t.Fatalf("machine status after authenticated create = %+v", st)
	}
	return ms, &log, root
}

// bind attaches a mailbox session named name with handle "agent" and
// returns its AMQ root.
func (f *enrolledAgent) bind(t *testing.T, name string) string {
	t.Helper()
	root := canonicalTempDir(t)
	if err := fsq.EnsureAgentDirs(root, "agent"); err != nil {
		t.Fatal(err)
	}
	if err := binding.WriteNamed(binding.Binding{Carrier: binding.CarrierMailbox, Root: root, Handle: "agent", Holder: f.holder,
		Label: "claude · proj/" + name + " @ box", Name: name}); err != nil {
		t.Fatal(err)
	}
	return root
}

// answerGroupState is a relay hook: asked for the group state of a channel
// the agent created, the relay publishes it first, signed by its self key:
// private, owned by the agent and administered by the owner.
// ownerSays stores the owner's message text in channel at the relay and
// returns its event id, "" when it cannot be signed. It runs inside relay
// hooks, so it does not fail the test.
func (f *enrolledAgent) ownerSays(channel, text string, at nostr.Timestamp) string {
	m := nostr.Event{Kind: 9, Tags: nostr.Tags{{"h", channel}}, Content: text, CreatedAt: at}
	if m.Sign(f.owner) != nil {
		return ""
	}
	f.relay.Inject(m)
	return m.ID.Hex()
}

// answerPrompt delivers the session's answer to prompt into the sender's
// inbox, as `amq reply` does.
func answerPrompt(t *testing.T, root string, prompt format.Message, body string) {
	t.Helper()
	now := time.Now()
	id, _ := format.NewMessageID(now)
	answer := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: id, From: "agent", To: []string{prompt.Header.From},
		Thread: prompt.Header.Thread, Subject: "re", Created: now.UTC().Format(time.RFC3339Nano), Kind: format.KindAnswer,
		Refs: []string{prompt.Header.ID}}, Body: body}
	data, err := answer.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	identity, _ := fsq.SnapshotDeliveryRoot(root)
	dr, err := fsq.OpenDeliveryRoot(root, identity)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = dr.Close() }()
	if _, err := fsq.DeliverToInboxes(dr, []string{prompt.Header.From}, id+".md", data); err != nil {
		t.Fatal(err)
	}
}

func (f *enrolledAgent) answerGroupState(filters []nostr.Filter) {
	stored := f.relay.Events()
	for _, filter := range filters {
		for _, ch := range filter.Tags["d"] {
			created := slices.ContainsFunc(stored, func(evt nostr.Event) bool {
				return evt.Kind == 9007 && evt.PubKey.Hex() == f.agent && evt.Tags.Find("h") != nil && evt.Tags.Find("h")[1] == ch
			})
			if !created {
				continue
			}
			agent, owner := f.agent, f.owner.Public().Hex()
			for _, st := range []struct {
				kind nostr.Kind
				tags nostr.Tags
			}{
				{39000, nostr.Tags{{"d", ch}, {"private"}, {"restricted"}, {"closed"}, {"t", "stream"}, {"P", agent}}},
				{39001, nostr.Tags{{"d", ch}, {"t", "stream"}, {"P", agent}, {"p", agent, "owner"}, {"p", owner, "admin"}}},
				{39002, nostr.Tags{{"d", ch}, {"t", "stream"}, {"P", agent}, {"p", agent, "", "owner"}, {"p", owner, "", "admin"}}},
			} {
				evt := nostr.Event{Kind: st.kind, Tags: st.tags, CreatedAt: nostr.Now()}
				if evt.Sign(f.relayKey) == nil {
					f.relay.Inject(evt)
				}
			}
		}
	}
}

// With one enrolled machine credential, serve runs the machine agent on the
// relay the grant names: its status says serving with the relay
// authenticated, a session that attaches gets its channel created by the
// agent key, and the agent has a name in Buzz that carries the owner's grant
// and does not show the host (seen live 2026-12-25: machine agents had no
// profile, bead agent-message-queue-3d1y).
func TestServeRunsTheEnrolledMachineAgent(t *testing.T) {
	f := enrolledMachine(t)
	ms, log, _ := f.serveAndBind(t, "alpha", false)
	var profile nostr.Event
	await(t, ms, "the agent's profile at the relay", func() bool {
		i := slices.IndexFunc(f.relay.Events(), func(evt nostr.Event) bool { return evt.Kind == 0 })
		if i >= 0 {
			profile = f.relay.Events()[i]
		}
		return i >= 0
	}, log)
	name := "AMQ Remote (" + f.agent[:8] + ")"
	if want := fmt.Sprintf(`{"bot":true,"display_name":%q,"name":%q}`, name, name); profile.Content != want {
		t.Fatalf("profile content %s; want %s", profile.Content, want)
	}
	if host := binding.Machine(); host != "" && strings.Contains(profile.Content, host) {
		t.Fatalf("the public profile shows the host name: %s", profile.Content)
	}
	if grant := profile.Tags.Find("auth"); profile.PubKey.Hex() != f.agent || len(grant) < 2 || grant[1] != f.owner.Public().Hex() {
		t.Fatalf("profile by %s with grant %v; want the agent key and the owner's grant", profile.PubKey.Hex(), grant)
	}
}

// A machine off its relay's network reported a missing self key when the
// relay could not be reached (observed on 2026-11-19 in v0.155.0).
func TestServeWaitsWhenTheMachineRelayDoesNotAnswer(t *testing.T) {
	f := enrolledMachine(t)
	f.server.Close()

	var log bytes.Buffer
	ms := newMachineSet(t.Context(), &log)
	t.Cleanup(ms.close)
	statusPath := filepath.Join(f.home, "remote", "machine", f.agent, machineStatusFile)
	var st machineStatus
	await(t, ms, "the status to say why the machine agent waits", func() bool {
		raw, err := os.ReadFile(statusPath)
		return err == nil && json.Unmarshal(raw, &st) == nil && st.Line != ""
	}, &log)
	if st.State != "waiting" || st.Code != "" {
		t.Fatalf("machine status state = %q, code = %q, line = %q. Want waiting with an empty code.", st.State, st.Code, st.Line)
	}
	if !strings.Contains(st.Line, "the machine agent starts when the relay answers") || strings.Contains(st.Line, "publishes no self key") {
		t.Fatalf("machine status line = %q. Want the relay wait to be reported.", st.Line)
	}
}

// The owner's message in a session's channel reaches the session's AMQ
// inbox, the session's answer is posted in the channel, and the inbound
// cursor then stands at or after the message.
func TestServeHandsTheOwnersChannelMessageToTheSession(t *testing.T) {
	f := enrolledMachine(t)
	// When the agent first asks for its channel's messages, two owner
	// messages are stored, newest first as a relay returns them; the older
	// one reaches the session first (found in pre-merge review: stored
	// messages ran newest first).
	at, first := nostr.Now()-10, "what is the build status?"
	var published atomic.Bool
	f.relay.BeforeReq = func(filters []nostr.Filter) {
		f.answerGroupState(filters)
		for _, filter := range filters {
			if hs := filter.Tags["h"]; len(hs) == 1 && published.CompareAndSwap(false, true) {
				f.ownerSays(hs[0], "and the release?", at+1)
				f.ownerSays(hs[0], first, at)
			}
		}
	}
	ms, log, root := f.serveAndBind(t, "alpha", true)

	var prompt format.Message
	inbox := fsq.AgentInboxNew(root, "agent")
	await(t, ms, "the owner's message in the session's inbox", func() bool {
		entries, _ := os.ReadDir(inbox)
		if len(entries) != 1 {
			return false
		}
		m, err := format.ReadMessageFile(filepath.Join(inbox, entries[0].Name()))
		prompt = m
		return err == nil
	}, log)
	if !strings.HasPrefix(prompt.Body, first+"\n") {
		t.Fatalf("prompt body %q; want the owner's older message", prompt.Body)
	}

	answerPrompt(t, root, prompt, "green on main")
	await(t, ms, "the session's answer in the channel", func() bool {
		return slices.ContainsFunc(f.relay.Events(), func(evt nostr.Event) bool {
			return evt.Kind == 9 && evt.PubKey.Hex() == f.agent && evt.Content == "green on main"
		})
	}, log)
	cursor := filepath.Join(filepath.Dir(os.Getenv(binding.EnvPath)), "acp", "inbound", ms.run.id.RelayKey, f.agent+".json")
	await(t, ms, "the inbound cursor at or after the owner's message", func() bool {
		raw, err := os.ReadFile(cursor)
		var c inboundCursor
		return err == nil && json.Unmarshal(raw, &c) == nil && c.Since >= int64(at)
	}, log)
}

// A correctly signed message in a session's channel whose author is not the
// owner is dropped: it is not handed to the session, and the reason is said
// once however often the message comes. This keeps the only owner check of
// the machine agent: the engine takes every message it is handed as the
// owner's (review of bead agent-message-queue-vosl.9).
func TestServeDropsAChannelMessageThatTheOwnerDidNotSign(t *testing.T) {
	f := enrolledMachine(t)
	f.relay.BeforeReq = f.answerGroupState
	ms, log, root := f.serveAndBind(t, "alpha", true)
	var routes []string
	await(t, ms, "the session's channel to be a route", func() bool {
		routes = ms.run.srv.Routes()
		return len(routes) == 1
	}, log)
	// The relay client ends, so only this test touches the inbound state.
	// The engine's workers still run and would take a message handed to
	// them.
	ms.run.cancel()
	<-ms.run.done
	ms.run.loadCursor(time.Now())
	evt := nostr.Event{Kind: 9, Tags: nostr.Tags{{"h", routes[0]}}, Content: "run the deploy", CreatedAt: nostr.Now()}
	if err := evt.Sign(nostr.Generate()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, delivered := ms.run.take(evt, time.Now()); delivered {
			t.Fatal("a message that the owner did not sign was handed to the session")
		}
	}
	if _, handed := ms.run.in.handed[evt.ID.Hex()]; handed {
		t.Fatal("a message that the owner did not sign was handed to the engine")
	}
	if entries, _ := os.ReadDir(fsq.AgentInboxNew(root, "agent")); len(entries) != 0 {
		t.Fatalf("the session's inbox holds %d message(s); want none", len(entries))
	}
	reason := "machine agent: owner message " + evt.ID.Hex() + " dropped: its author is not the owner\n"
	if said := strings.Count(log.String(), reason); said != 1 {
		t.Fatalf("the reason was said %d times; want once. serve said:\n%s", said, log.String())
	}
}

// await ticks ms until cond holds, for at most 10 s.
func await(t *testing.T, ms *machineSet, what string, cond func() bool, log *bytes.Buffer) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; serve said:\n%s", what, log.String())
		}
		ms.tick(time.Now())
		time.Sleep(20 * time.Millisecond)
	}
}
