package board

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func TestPasskeyStatusPublishesOnlySanitizedMetadata(t *testing.T) {
	model := Model{Passkey: &passkey.Status{State: "ready", Fingerprint: strings.Repeat("a", 64), RegisteredAt: "2026-12-13T22:00:00Z"}}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"passkey":{"state":"ready","fingerprint":"`+strings.Repeat("a", 64)+`","registered_at":"2026-12-13T22:00:00Z"}`) {
		t.Fatalf("public passkey status = %s", raw)
	}
	// The footer says "Passkey ready" in plain words, with no fingerprint and
	// no registration stamp.
	footer := passkeyFooter(t, model)
	if !strings.Contains(footer, `data-passkey-status>Passkey ready</p>`) || strings.Contains(footer, "aaaaaaaa") || strings.Contains(footer, "2026-12-13") || strings.Contains(footer, "registered") {
		t.Fatalf("footer passkey status = %s", footer)
	}
}

// passkeyFooter is the rendered sidebar footer of a page with this model.
func passkeyFooter(t *testing.T, model Model) string {
	t.Helper()
	var page strings.Builder
	if err := WriteHTML(&page, model, ""); err != nil {
		t.Fatal(err)
	}
	return sourceBlock(t, page.String(), `<nav id="sidebar"`, "</nav>")
}

// fakePasskeyStore answers Load with a fixed result, so the status comes
// from the same reader the board uses.
type fakePasskeyStore struct {
	metadata passkey.Metadata
	err      error
}

func (s fakePasskeyStore) Load(context.Context) (passkey.Metadata, error) { return s.metadata, s.err }
func (fakePasskeyStore) Create(context.Context, passkey.Metadata) error   { return nil }
func (fakePasskeyStore) Save(context.Context, passkey.Metadata) error     { return nil }
func (fakePasskeyStore) Delete(context.Context) error                     { return nil }

// A passkey that cannot sign tells the owner in plain words before a
// one-way answer fails. A state the board does not know shows no line. The
// Keychain store's own errors (internal/passkey maps each security tool exit
// to one of them) each give one footer line.
func TestPasskeyFooterNamesEveryNotReadyState(t *testing.T) {
	for _, test := range []struct {
		name  string
		store passkey.Store
		want  string
	}{
		{"no passkey registered", fakePasskeyStore{err: passkey.ErrNoKey}, "Passkey not set up"},
		{"no Keychain on this computer", fakePasskeyStore{err: passkey.ErrUnsupported}, "Passkey not available on this computer"},
		{"metadata unreadable", fakePasskeyStore{err: errors.New("keychain item is locked")}, "Passkey could not be read"},
		{"Keychain refused the read", fakePasskeyStore{err: passkey.ErrKeychainRefused}, "Passkey could not be read"},
		{"metadata does not decode", fakePasskeyStore{err: passkey.ErrDecodeFailed}, "Passkey could not be read"},
		{"metadata invalid", fakePasskeyStore{}, "Passkey could not be read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			status := passkey.ReadStatus(t.Context(), test.store)
			footer := passkeyFooter(t, Model{Passkey: &status})
			if !strings.Contains(footer, `data-passkey-status>`+test.want+`</p>`) {
				t.Fatalf("footer for %s state %q = %s", test.name, status.State, footer)
			}
			if status.Detail != "" && strings.Contains(footer, status.Detail) || strings.Contains(footer, "locked") {
				t.Fatalf("footer shows the raw detail: %s", footer)
			}
		})
	}
	footer := passkeyFooter(t, Model{Passkey: &passkey.Status{State: "migrating", Detail: "new state"}})
	if strings.Contains(footer, "data-passkey-status") || strings.Contains(footer, "new state") {
		t.Fatalf("an unknown passkey state shows a line: %s", footer)
	}
}
