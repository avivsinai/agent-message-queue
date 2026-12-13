package gate

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestFindSharedSecret(t *testing.T) {
	privateKey := "-----BEGIN " + "PRIVATE KEY-----\nvalue\n-----END " + "PRIVATE KEY-----"
	jwt := testenv.FakeToken("eyJ", 12) + "." + testenv.FakeToken("", 8) + "." + testenv.FakeToken("", 12)
	for _, tc := range []struct {
		name     string
		value    string
		wantKind string
		wantLine int
	}{
		{name: "token", value: "first line\n" + testenv.FakeToken("ghp_", 36), wantKind: "token", wantLine: 2},
		{name: "JWT", value: jwt, wantKind: "JWT", wantLine: 1},
		{name: "bearer or basic token", value: "Bearer " + testenv.FakeToken("", 20), wantKind: "bearer/basic token", wantLine: 1},
		{name: "URL credential", value: "https://u:p@host", wantKind: "URL credential", wantLine: 1},
		{name: "Slack webhook", value: "https://hooks.slack.com/services/T000/B000/" + testenv.FakeToken("", 7), wantKind: "Slack webhook", wantLine: 1},
		{name: "private key", value: privateKey, wantKind: "private key", wantLine: 1},
		{name: "authorization header", value: "Authorization: Bearer short.token", wantKind: "authorization header", wantLine: 1},
		{name: "named value", value: "password=" + testenv.FakeToken("", 12), wantKind: "named value", wantLine: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, line, ok := FindSharedSecret(tc.value)
			if !ok || kind != tc.wantKind || line != tc.wantLine {
				t.Fatalf("FindSharedSecret() = %q, %d, %v; want %q, %d, true", kind, line, ok, tc.wantKind, tc.wantLine)
			}
		})
	}
}
