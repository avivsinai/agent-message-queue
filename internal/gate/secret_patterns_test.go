package gate

import (
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestFindSharedSecret(t *testing.T) {
	jwt := testenv.FakeToken("eyJ", 12) + "." + testenv.FakeToken("", 8) + "." + testenv.FakeToken("", 12)
	for _, tc := range []struct {
		name     string
		value    string
		wantKind string
		wantLine int
	}{
		{name: "empty", value: ""},
		{name: "ordinary", value: "The parser is ready for review."},
		{name: "authorization assignment", value: "authorization := ..."},
		{name: "token formatting", value: "token = %q"},
		{name: "password reference", value: "password: see vault"},
		{name: "environment reference", value: "api_key=${API_KEY}"},
		{name: "short authorization", value: "Authorization: Bearer short.token"},
		{name: "commit", value: strings.Repeat("a", 40)},
		{name: "UUID", value: "123e4567-e89b-12d3-a456-426614174000"},
		{name: "token prose", value: "pass the token to the parser"},
		{name: "prefixed token on second line", value: "ordinary first line\ncredential: " + testenv.FakeToken("ghp_", 36), wantKind: "token", wantLine: 2},
		{name: "AKIA token", value: testenv.FakeToken("AKIA", 16), wantKind: "token", wantLine: 1},
		{name: "Slack token", value: testenv.FakeToken("xoxb-", 12), wantKind: "token", wantLine: 1},
		{name: "SDK token", value: testenv.FakeToken("sk-", 24), wantKind: "token", wantLine: 1},
		{name: "JWT", value: jwt, wantKind: "JWT", wantLine: 1},
		{name: "bare bearer", value: "Bearer " + testenv.FakeToken("", 20), wantKind: "bearer/basic token", wantLine: 1},
		{name: "URL credential", value: "https://u:p@host", wantKind: "URL credential", wantLine: 1},
		{name: "Slack webhook", value: "https://hooks.slack.com/services/T000/B000/" + testenv.FakeToken("", 7), wantKind: "Slack webhook", wantLine: 1},
		{name: "private key", value: "before\n-----BEGIN PRIVATE KEY-----\nvalue\n-----END PRIVATE KEY-----", wantKind: "private key", wantLine: 2},
		{name: "earliest match across patterns", value: "Bearer " + testenv.FakeToken("", 20) + "\n-----BEGIN PRIVATE KEY-----", wantKind: "bearer/basic token", wantLine: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind, line, ok := FindSharedSecret(tc.value)
			if !ok {
				if tc.wantKind != "" {
					t.Fatalf("FindSharedSecret() found nothing, want %s on line %d", tc.wantKind, tc.wantLine)
				}
				return
			}
			if kind != tc.wantKind || line != tc.wantLine {
				t.Fatalf("FindSharedSecret() = %q, %d, want %q, %d", kind, line, tc.wantKind, tc.wantLine)
			}
		})
	}
}

func TestNamedValuePatternsRemainRedactionOnly(t *testing.T) {
	const value = "password: see vault"
	if _, _, ok := FindSharedSecret(value); ok {
		t.Fatal("named-value reference produced a warning match")
	}
	if got := RedactSharedSecrets(value, "[hidden]"); got == value {
		t.Fatal("named-value reference was not redacted")
	}
}
