//go:build darwin

package passkey

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fakeSecurity(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "security")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestKeychainProfileAndCreateOnlyArgs(t *testing.T) {
	one := platformStore("one").(keychainStore)
	two := platformStore("two").(keychainStore)
	if one.account != "board-signoff-one" || two.account != "board-signoff-two" || one.account == two.account {
		t.Fatalf("profile accounts = %q and %q", one.account, two.account)
	}
	create := keychainSaveArgs(one.account, "public", false)
	update := keychainSaveArgs(one.account, "public", true)
	if slices.Contains(create, "-U") || !slices.Contains(update, "-U") {
		t.Fatalf("create args = %q, update args = %q", create, update)
	}
}

func TestKeychainCreateWritesOnlyPublicMetadata(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "args")
	store := keychainStore{account: "board-signoff-test", security: fakeSecurity(t, `printf '%s\n' "$@" > "`+capture+`"`)}
	challenge := []byte("registration challenge")
	clientData, attestation := registrationVector(challenge, "localhost", "http://localhost:51234", webauthnFlagUP|webauthnFlagUV|0x40)
	key, err := VerifyRegistration(challenge, "localhost", "http://localhost:51234", clientData, attestation)
	if err != nil {
		t.Fatal(err)
	}
	metadata := Metadata{Key: key, RegisteredAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	if err := store.Create(context.Background(), metadata); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if slices.Contains(args, "-U") {
		t.Fatalf("create args contain -U: %q", args)
	}
	var payload []byte
	for index, arg := range args {
		if arg == "-X" && index+1 < len(args) {
			payload, err = hex.DecodeString(args[index+1])
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(payload, &document); err != nil {
		t.Fatal(err)
	}
	if len(document) != 2 || document["key"] == nil || document["registered_at"] == nil {
		t.Fatalf("payload fields = %s", payload)
	}
	var keyFields map[string]json.RawMessage
	if err := json.Unmarshal(document["key"], &keyFields); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"credential_id", "spki", "alg", "rp_id", "origin", "backup_eligible"} {
		if keyFields[field] == nil {
			t.Fatalf("payload misses %s: %s", field, payload)
		}
		delete(keyFields, field)
	}
	if len(keyFields) != 0 {
		t.Fatalf("payload has extra fields: %s", payload)
	}
}

func TestKeychainErrorClassesHideRawText(t *testing.T) {
	const raw = "raw OS text that must stay hidden"
	for _, tc := range []struct {
		name, script string
		args         []string
		want         error
	}{
		{name: "missing", script: "printf '" + raw + "' >&2; exit 44", args: []string{"delete-generic-password"}, want: ErrNoKey},
		{name: "exists", script: "printf 'already exists " + raw + "' >&2; exit 1", args: []string{"add-generic-password"}, want: ErrItemExists},
		{name: "refused", script: "printf '" + raw + "' >&2; exit 1", args: []string{"delete-generic-password"}, want: ErrKeychainRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := keychainStore{account: "board-signoff-test", security: fakeSecurity(t, tc.script)}
			_, err := store.run(context.Background(), tc.args...)
			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), raw) {
				t.Fatalf("error = %v; want %v without raw text", err, tc.want)
			}
		})
	}
}

// ReadStatus reads through the real Keychain store: the security tool's exit
// 44 is a missing passkey, any other exit or output that does not decode is
// unreadable metadata. The tool's raw text never reaches the status.
func TestReadStatusThroughTheKeychainStore(t *testing.T) {
	unreadable := Status{State: "unavailable", Detail: "Passkey metadata is unavailable."}
	for _, tc := range []struct {
		name, script string
		want         Status
	}{
		{name: "missing item", script: "printf 'raw tool text' >&2; exit 44", want: Status{State: "unregistered", Detail: "No passkey is registered."}},
		{name: "refused read", script: "printf 'raw tool text' >&2; exit 1", want: unreadable},
		{name: "output that does not decode", script: "printf 'raw tool text'", want: unreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := keychainStore{account: "board-signoff-test", security: fakeSecurity(t, tc.script)}
			if got := ReadStatus(context.Background(), store); got != tc.want {
				t.Fatalf("status = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestKeychainDecodeErrorHidesRawText(t *testing.T) {
	store := keychainStore{account: "board-signoff-test", security: fakeSecurity(t, "printf 'raw decode text'")}
	if _, err := store.Load(context.Background()); !errors.Is(err, ErrDecodeFailed) || strings.Contains(err.Error(), "raw decode text") {
		t.Fatalf("decode error = %v", err)
	}
}
