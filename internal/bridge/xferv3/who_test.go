package xferv3

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"net"
	"reflect"
	"testing"
	"time"
)

// A host answers one agent list query with a signed card for the binding that
// it holds, and the reader verifies the kept bytes again later.
func TestWhoAnswerIsSignedForTheBoundSession(t *testing.T) {
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x31}, ed25519.SeedSize))
	asker, answerer := testStatic(t, 0x32), testStatic(t, 0x33)
	issuer, err := ParseHost("box")
	if err != nil {
		t.Fatal(err)
	}
	scope, err := WhoSessionScope("alpha")
	if err != nil {
		t.Fatal(err)
	}
	binding := WhoBinding{Issuer: issuer, Generation: "g1", Project: "shop", Scope: scope}
	observed := time.UnixMilli(1_800_000_000_123).UTC()
	card := WhoCard{Observed: observed, Person: "Dana", Agents: []WhoAgent{
		{Session: "alpha", Handle: "writer"},
		{Session: "alpha", Handle: "lead", Harness: "claude", State: WhoWorking, Since: observed.Add(-time.Minute)},
	}}

	left, right := net.Pipe()
	t.Cleanup(func() { _, _ = left.Close(), right.Close() })
	answered := make(chan error, 1)
	go func() {
		session, err := Accept(right, answerer, asker.Public(), rand.Reader)
		if err == nil {
			err = AnswerWho(session, key, binding, func() (WhoCard, error) { return card, nil })
		}
		answered <- err
	}()
	session, err := Dial(left, asker, answerer.Public(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pinned := key.Public().(ed25519.PublicKey)
	answer, err := QueryWho(session, pinned, binding)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	want := card
	want.Agents = []WhoAgent{card.Agents[1], card.Agents[0]}
	if !reflect.DeepEqual(answer.Card, want) {
		t.Fatalf("card = %+v, want %+v", answer.Card, want)
	}
	kept, err := OpenWho(answer.Signed(), pinned, binding)
	if err != nil || !reflect.DeepEqual(kept.Card, want) {
		t.Fatalf("kept card = %+v, %v", kept.Card, err)
	}
}

func testStatic(t *testing.T, fill byte) Static {
	t.Helper()
	static, err := StaticFromSeed(bytes.Repeat([]byte{fill}, ed25519.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	return static
}
