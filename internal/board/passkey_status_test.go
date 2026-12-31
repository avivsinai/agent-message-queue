package board

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

func TestPasskeyStatusPublishesOnlyTheState(t *testing.T) {
	status := passkey.StatusOf([]passkey.Registered{{Name: "laptop", Host: "localhost"}}, nil)
	model := Model{Passkey: &status}
	raw, err := json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"passkey":{"state":"ready"}`) || strings.Contains(string(raw), "laptop") {
		t.Fatalf("public passkey status = %s", raw)
	}
	// A passkey that is ready needs no line in the footer.
	if footer := passkeyFooter(t, model); strings.Contains(footer, "data-passkey-status") {
		t.Fatalf("footer of a ready passkey = %s", footer)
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

// A passkey that cannot sign tells the owner in plain words before a one-way
// answer fails, and the page never shows the path of the key file. A state
// the board does not know shows no line.
func TestPasskeyFooterNamesEveryNotReadyState(t *testing.T) {
	for _, test := range []struct {
		name, want string
		err        error
	}{
		{name: "no passkey registered", want: "Passkey approval is off"},
		{name: "key file unreadable", err: errors.New("passkey file /private/passkeys.json: mode is 0644"), want: "Passkey could not be read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			status := passkey.StatusOf(nil, test.err)
			footer := passkeyFooter(t, Model{Passkey: &status})
			if !strings.Contains(footer, `data-passkey-status>`+test.want+`</p>`) {
				t.Fatalf("footer for %s state %q = %s", test.name, status.State, footer)
			}
			if status.Detail != "" && strings.Contains(footer, status.Detail) || strings.Contains(status.Detail+footer, "passkeys.json") {
				t.Fatalf("footer shows the raw detail: %s", footer)
			}
		})
	}
	split := passkeyFooter(t, Model{Passkey: &passkey.Status{State: "ready", Proxy: "unregistered"}})
	if !strings.Contains(split, `data-passkey-status>Passkey approval is off on the private address</p>`) {
		t.Fatalf("footer with a key on localhost only = %s", split)
	}
	footer := passkeyFooter(t, Model{Passkey: &passkey.Status{State: "migrating", Detail: "new state"}})
	if strings.Contains(footer, "data-passkey-status") || strings.Contains(footer, "new state") {
		t.Fatalf("an unknown passkey state shows a line: %s", footer)
	}
}
