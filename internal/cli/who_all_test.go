package cli

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/bridge"
	"github.com/avivsinai/agent-message-queue/internal/bridge/xferv3"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/presence"
	"github.com/avivsinai/agent-message-queue/internal/team"
)

// who --all shows the bound session of a paired host with its observation
// time, keeps that list with the first silent time while the host does not
// answer, and replaces it at the next answer. A sibling session, a path, a
// note and a task title stay on the host, and a wake alone shows no work.
func TestWhoAllShowsBoundSessionThroughSilenceAndRecovery(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	localBase, remoteBase := whoAllTestBase(t, "here", "me"), whoAllTestBase(t, "alpha", "director", "sleeper")
	if err := fsq.EnsureAgentDirs(filepath.Join(remoteBase, "beta"), "hidden"); err != nil {
		t.Fatal(err)
	}
	record, err := team.NewRecord(team.Declaration{
		Schema: team.SchemaVersion, Name: "alpha", Repo: filepath.Dir(remoteBase), Session: "alpha", State: "open", Origin: team.OriginDeclared,
		Lead:   team.Seat{Handle: "director", Program: "/private-tools/claude", Model: "m", Worktree: filepath.Dir(remoteBase)},
		Coders: []team.Seat{}, CreatedUTC: "1999-12-31T00:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := team.EnsureRecord(remoteBase, record); err != nil {
		t.Fatal(err)
	}

	synctest.Test(t, func(t *testing.T) {
		start := time.Now().UTC()
		alpha := filepath.Join(remoteBase, "alpha")
		for _, p := range []presence.Presence{
			{Schema: 1, Handle: "director", LastSeen: start.Format(time.RFC3339Nano), Note: "secret-note",
				HookActivity: &presence.HookActivity{State: "running", ObservedAt: start.Format(time.RFC3339Nano), SessionID: "secret-id"}},
			{Schema: 1, Handle: "sleeper", LastSeen: start.Format(time.RFC3339Nano)},
		} {
			if err := presence.Write(alpha, p); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(time.Minute)

		remote := whoLocal{
			Base: remoteBase, Binding: whoAllTestBinding(t, "box", "alpha"), Person: "Dana",
			TaskTitle: func(string, string) string { return "secret-title" },
		}
		key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x51}, ed25519.SeedSize))
		silent := false
		open := func(ctx context.Context) (whoLink, error) { return whoAllTestLink(t, ctx, remote, key, silent) }
		current := func(_ context.Context, fn func()) error { fn(); return nil }
		peer := whoPeer{Pairing: [32]byte{1}, Key: key.Public().(ed25519.PublicKey), Binding: remote.Binding, Open: open, WhileCurrent: current}
		var text string
		run := func(peers ...whoPeer) []whoRow {
			t.Helper()
			var rows []whoRow
			for _, asJSON := range []bool{false, true} {
				var out, notes bytes.Buffer
				err := writeWhoAll(t.Context(), whoAllRequest{
					Local: whoLocal{Base: localBase, Binding: whoAllTestBinding(t, "amber", "here")},
					Peers: peers, JSON: asJSON, Now: time.Now, Out: &out, Notes: &notes,
				})
				if err != nil || notes.Len() != 0 {
					t.Fatalf("who --all: %v; notes %q", err, notes.String())
				}
				requireNoWhoAllSecret(t, out.String(), remoteBase)
				if !asJSON {
					text = out.String()
				} else if err := json.Unmarshal(out.Bytes(), &rows); err != nil {
					t.Fatal(err)
				}
			}
			return rows
		}

		rows := run(peer)
		if len(rows) != 3 || *rows[0].Handle != "me" || !rows[0].Local || *rows[1].Handle != "director" || *rows[2].Handle != "sleeper" {
			t.Fatalf("rows = %+v", rows)
		}
		first := start.Add(time.Minute)
		if d := rows[1]; d.Host != "box" || *d.Person != "Dana" || d.Project == nil || *d.Project != "shop" || *d.Session != "alpha" || d.Harness != "claude" ||
			d.State != "working" || !d.Since.Equal(start) || !d.AsOf.Equal(first) || d.SilentSince != nil {
			t.Fatalf("director = %+v", d)
		}
		if s := rows[2]; s.State != "unknown" || s.Since != nil || s.Harness != "unknown" {
			t.Fatalf("a wake alone gave %+v", s)
		}
		requireNoWhoAllSecret(t, string(whoAllSignedBytes(t, home)), remoteBase)

		// The host sleeps. A peer with the same name and another pairing never
		// answered, so it gets none of the kept rows.
		silent = true
		time.Sleep(time.Hour)
		missed := time.Now().UTC()
		changed := peer
		changed.Pairing = [32]byte{2}
		rows = run(peer, changed)
		if elapsed := time.Since(missed); elapsed > 2*whoAllBudget {
			t.Fatalf("two runs with silent hosts took %v", elapsed)
		}
		if len(rows) != 4 || rows[1].Handle != nil || rows[1].AsOf != nil || *rows[2].Handle != "director" ||
			!rows[2].AsOf.Equal(first) || rows[2].SilentSince == nil || !rows[2].SilentSince.Equal(missed) {
			t.Fatalf("rows after a miss = %+v", rows)
		}
		if !strings.Contains(text, first.Format(time.RFC3339)) || !strings.Contains(text, missed.Format(time.RFC3339)) {
			t.Fatalf("text after a miss lacks its times:\n%s", text)
		}

		silent = false
		time.Sleep(time.Hour)
		recovered := time.Now().UTC()
		rows = run(peer)
		if len(rows) != 3 || !rows[1].AsOf.Equal(recovered) || rows[1].SilentSince != nil {
			t.Fatalf("rows after recovery = %+v", rows)
		}
	})
}

// A live lookup lost every signed row when another process held the
// cache lock until the five-second command deadline.
func TestWhoAllKeepsFreshAnswerWhenCacheIsBusy(t *testing.T) {
	clearSendMailboxTestEnv(t)
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	local := whoLocal{Base: whoAllTestBase(t, "here", "me"), Binding: whoAllTestBinding(t, "amber", "here")}
	remote := whoLocal{Base: whoAllTestBase(t, "there", "helper"), Binding: whoAllTestBinding(t, "box", "there")}
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x51}, ed25519.SeedSize))
	synctest.Test(t, func(t *testing.T) {
		peer := whoPeer{
			Key: key.Public().(ed25519.PublicKey), Binding: remote.Binding,
			Open:         func(ctx context.Context) (whoLink, error) { return whoAllTestLink(t, ctx, remote, key, false) },
			WhileCurrent: func(_ context.Context, fn func()) error { fn(); return nil },
		}
		home, err := openWhoHome()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = home.Close() }()
		file, err := home.OpenLockFile(whoCacheDir, peer.cacheName()+".lock", 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		if err := lock.Lock(file); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), whoAllBudget)
		defer cancel()
		var out, notes bytes.Buffer
		err = writeWhoAll(ctx, whoAllRequest{Local: local, Peers: []whoPeer{peer}, Now: time.Now, Out: &out, Notes: &notes})
		if err != nil || ctx.Err() != nil || !strings.Contains(out.String(), "helper") || !strings.Contains(notes.String(), "not saved") {
			t.Fatalf("lookup with busy cache: %v, output %q, notes %q", err, out.String(), notes.String())
		}
	})
}

// Review found that a replaced Pi still appeared to be working on a paired
// host after the local presence list had stopped showing its activity.
func TestWhoCardHidesDisplacedHookActivity(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := whoAllTestBase(t, "alpha", "worker")
	root := filepath.Join(base, "alpha")
	local := whoLocal{Base: base, Binding: whoAllTestBinding(t, "box", "alpha")}
	now := time.Now().UTC().Truncate(time.Millisecond)
	writePresencePiGeneration(t, root, "worker", "first")
	if err := presence.Write(root, presence.Presence{
		Schema: 1, Handle: "worker", LastSeen: now.Format(time.RFC3339Nano),
		HookActivity: &presence.HookActivity{State: "running", ObservedAt: now.Format(time.RFC3339Nano), SourceGeneration: "first"},
	}); err != nil {
		t.Fatal(err)
	}
	card, err := local.Card(now)
	if err != nil || len(card.Agents) != 1 || card.Agents[0].State != xferv3.WhoWorking {
		t.Fatalf("current activity = %+v, %v", card.Agents, err)
	}
	writePresencePiGeneration(t, root, "worker", "replacement")
	card, err = local.Card(now)
	if err != nil || len(card.Agents) != 1 || card.Agents[0].State != xferv3.WhoUnknown || !card.Agents[0].Since.IsZero() {
		t.Fatalf("displaced activity = %+v, %v", card.Agents, err)
	}
}

// A project scope lists the base queue and each session. Regression from a
// review of this change: one old session name that the signed list could not
// hold made the host refuse the whole list.
func TestWhoProjectScopeKeepsListWithOldSessionNames(t *testing.T) {
	clearSendMailboxTestEnv(t)
	base := whoAllTestBase(t, "alpha", "director")
	for root, handle := range map[string]string{base: "keeper", filepath.Join(base, "Old Plan"): "writer"} {
		if err := fsq.EnsureAgentDirs(root, handle); err != nil {
			t.Fatal(err)
		}
	}
	// Windows refuses this folder name, and then there is nothing to leave out.
	_ = fsq.EnsureAgentDirs(filepath.Join(base, "Bad\nName"), "lost")
	synctest.Test(t, func(t *testing.T) {
		binding := whoAllTestBinding(t, "box", "alpha")
		binding.Scope = xferv3.WhoProjectScope()
		key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x51}, ed25519.SeedSize))
		link, err := whoAllTestLink(t, t.Context(), whoLocal{Base: base, Binding: binding}, key, false)
		if err != nil {
			t.Fatal(err)
		}
		var answer xferv3.WhoAnswer
		err = link.during(t.Context(), func() (err error) {
			answer, err = xferv3.QueryWho(link.Session, key.Public().(ed25519.PublicKey), binding)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, agent := range answer.Card.Agents {
			got = append(got, agent.Session+":"+agent.Handle)
		}
		if want := []string{":keeper", "Old Plan:writer", "alpha:director"}; !slices.Equal(got, want) {
			t.Fatalf("agents = %q, want %q", got, want)
		}
	})
}

// Regression from a review of this change: an answer that was stored after a
// later miss ended the old silence and lost the new one.
func TestWhoRecordKeepsMissStoredBeforeAnEarlierAnswer(t *testing.T) {
	at := func(second int64) time.Time { return time.Unix(second, 0).UTC() }
	record := whoRecord{}
	for _, attempt := range []whoAttempt{
		{asked: at(10), ended: at(15)},
		{asked: at(50), ended: at(55)},
		{asked: at(40), ended: at(42), answer: &xferv3.WhoAnswer{Card: xferv3.WhoCard{Observed: at(41)}}},
	} {
		record = record.after(attempt, at(60))
	}
	if !record.Contact.Equal(at(42)) || !record.SilentSince.Equal(at(50)) {
		t.Fatalf("contact %v, silent since %v", record.Contact, record.SilentSince)
	}
}

func whoAllTestBase(t *testing.T, session string, handles ...string) string {
	t.Helper()
	base := filepath.Join(t.TempDir(), ".agent-mail")
	writeTestRoster(t, base, `{"version":1,"agents":[]}`)
	for _, handle := range handles {
		if err := fsq.EnsureAgentDirs(filepath.Join(base, session), handle); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

func whoAllTestBinding(t *testing.T, host, session string) xferv3.WhoBinding {
	t.Helper()
	issuer, err := xferv3.ParseHost(host)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := xferv3.WhoSessionScope(session)
	if err != nil {
		t.Fatal(err)
	}
	return xferv3.WhoBinding{Issuer: issuer, Generation: "g1", Project: "shop", Scope: scope}
}

// whoAllTestLink runs the real handshake and exchange over an in-memory
// connection. A silent host reads the query and never answers.
func whoAllTestLink(t *testing.T, ctx context.Context, remote whoLocal, key ed25519.PrivateKey, silent bool) (whoLink, error) {
	asker, err := xferv3.StaticFromSeed(bytes.Repeat([]byte{0x52}, ed25519.SeedSize))
	if err != nil {
		return whoLink{}, err
	}
	answerer, err := xferv3.StaticFromSeed(bytes.Repeat([]byte{0x53}, ed25519.SeedSize))
	if err != nil {
		return whoLink{}, err
	}
	left, right := net.Pipe()
	t.Cleanup(synctest.Wait) // the host can still report its error
	go func() {
		session, err := xferv3.Accept(right, answerer, asker.Public(), rand.Reader)
		if err != nil {
			t.Errorf("accept: %v", err)
			return
		}
		if silent {
			for err == nil {
				_, _, err = session.Recv()
			}
			return
		}
		if err := (whoLink{Session: session, Conn: right}).during(ctx, func() error { return remote.Answer(session, key, time.Now) }); err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	session, err := xferv3.Dial(left, asker, answerer.Public(), rand.Reader)
	return whoLink{Session: session, Conn: left}, err
}

func whoAllSignedBytes(t *testing.T, home string) []byte {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(home, ".amq", "who", "*.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("kept lists = %v, %v", files, err)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	var record whoRecord
	if err := json.Unmarshal(raw, &record); err != nil || !bytes.Contains(record.Signed, []byte("director")) {
		t.Fatalf("kept list = %s, %v", raw, err)
	}
	return record.Signed
}

func requireNoWhoAllSecret(t *testing.T, shown, remoteBase string) {
	t.Helper()
	for _, secret := range []string{"beta", "hidden", "secret", "private-tools", remoteBase} {
		if strings.Contains(shown, secret) {
			t.Fatalf("%q left the host in:\n%s", secret, shown)
		}
	}
}

// Review found that a reply that failed verification looked like silence.
func TestWhoAllNotesRefusedAnswer(t *testing.T) {
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	remote := whoLocal{Base: whoAllTestBase(t, "there", "helper"), Binding: whoAllTestBinding(t, "box", "there")}
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x51}, ed25519.SeedSize))
	synctest.Test(t, func(t *testing.T) {
		peer := whoPeer{
			Key: ed25519.PublicKey(bytes.Repeat([]byte{0x12}, ed25519.PublicKeySize)), Binding: remote.Binding,
			Open:         func(ctx context.Context) (whoLink, error) { return whoAllTestLink(t, ctx, remote, key, false) },
			WhileCurrent: func(_ context.Context, fn func()) error { fn(); return nil },
		}
		ctx, cancel := context.WithTimeout(t.Context(), whoAllBudget)
		defer cancel()
		got := peer.list(ctx, t.Context(), time.Now)
		if !strings.Contains(got.note, "refused") || !got.record.card.Observed.IsZero() {
			t.Fatalf("unverified agent list: %+v", got)
		}
	})
}

// Review found that a queue with no project label advertised a made-up
// project named "local" to JSON readers.
func TestWhoAllLeavesAnUnlabeledProjectNull(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("the local link registry requires macOS or Linux")
	}
	clearSendMailboxTestEnv(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	root := whoAllTestBase(t, "", "reader")
	if err := bridge.WriteHostID(root, "desk"); err != nil {
		t.Fatal(err)
	}
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x51}, ed25519.SeedSize))
	if err := bridge.WriteIdentity(root, bridge.HostKey{Generation: "g1", Private: key}); err != nil {
		t.Fatal(err)
	}
	out, err := captureEnvStdout(t, func() error { return runWhoAll(root, "", true) })
	if err != nil {
		t.Fatal(err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &rows); err != nil || len(rows) != 1 || string(rows[0]["project"]) != "null" {
		t.Fatalf("project without a link: %s, %v", out, err)
	}
}
