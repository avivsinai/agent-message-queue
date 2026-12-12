package gate

import (
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestContainsSharedSecrets(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  bool
	}{
		{name: "empty", value: ""},
		{name: "ordinary", value: "The parser is ready for review."},
		{name: "token", value: "credential: " + testenv.FakeToken("ghp_", 36), want: true},
		{name: "named value", value: "password=not-a-real-password", want: true},
		{name: "authorization", value: "Authorization: Bearer short.token", want: true},
		{name: "private key", value: "-----BEGIN PRIVATE KEY-----\nvalue\n-----END PRIVATE KEY-----", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ContainsSharedSecrets(tc.value); got != tc.want {
				t.Fatalf("ContainsSharedSecrets() = %v, want %v", got, tc.want)
			}
		})
	}
}
