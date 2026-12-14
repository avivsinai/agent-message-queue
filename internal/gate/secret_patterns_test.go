package gate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/testenv"
)

func TestRedactJSONSecretValues(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{name: "double-quoted body", input: `curl -d "{\"password\":\"V\"}"`, want: `curl -d "{\"password\":\"***\"}"`},
		{name: "single-quoted shell body", input: `curl -d '{"password":"V"}'`, want: `curl -d '{"password":"***"}'`},
		{name: "spaces after colon", input: `curl -d '{"password": "V"}'`, want: `curl -d '{"password": "***"}'`},
		{name: "truncated value", input: `-d '{"password":"V`, want: `-d '{"password":"***`},
		{name: "numeric value", input: `{"password":12345}`, want: `{"password":***}`},
		{name: "numeric PIN", input: `{"pin":1234}`, want: `{"pin":***}`},
		{name: "escaped quote in raw value", input: `{"password":"ab\"cd"}`, want: `{"password":"***"}`},
		{name: "escaped quote in truncated raw value", input: `{"password":"ab\"cd`, want: `{"password":"***`},
		{name: "escaped quote in shell value", input: `-d "{\"password\":\"a\\\"b\"}"`, want: `-d "{\"password\":\"***\"}"`},
		{name: "array value", input: `{"token":["V"]}`, want: `{"token":[***]}`},
		{name: "nested structured values", input: `curl -d '{"token":["V",{"x":"]"}],"password":{"nested":"V"}}'`, want: `curl -d '{"token":[***],"password":{***}}'`},
		{name: "text before skipped key", input: `rm -rf ~/x; curl -d '{"user":"u","password":"V","token":["W"]}' https://h`, want: `rm -rf ~/x; curl -d '{"user":"u","password":"***","token":[***]}' https://h`},
		{name: "escaped quote before brace", input: `curl -d "{\"password\":\"a\\\"}V\"}" X`, want: `curl -d "{\"password\":\"***\"}" X`},
		{name: "dash key", input: `{"X-Auth-Token":"V"}`, want: `{"X-Auth-Token":"***"}`},
		{name: "escaped composite with trailing text", input: `curl -d "{\"token\":[\"a\\\"]V\"]}" X`, want: `curl -d "{\"token\":[***]}" X`},
		{name: "digit prefix command key", input: `{"2fa_token":"V"}`, want: `{"2fa_token":"***"}`},
		{name: "Unicode escape in key", input: `{"\u0070assword":"V"}`, want: `{"\u0070assword":"***"}`},
		{name: "mixed-case Unicode escape in key", input: `{"\u0050AssWord":"V"}`, want: `{"\u0050AssWord":"***"}`},
		{name: "shell-escaped Unicode key", input: `curl -d "{\"pass\\u0077ord\":\"V\"}" x`, want: `curl -d "{\"pass\\u0077ord\":\"***\"}" x`},
		{name: "legacy compact key names", input: `{"privatekey":"V","PrivateKey":"V","accesskey":"V","AccessKey":"V","sessionKey":"V","stripe_apikey":"V","x-apikey":"V"}`, want: `{"privatekey":"***","PrivateKey":"***","accesskey":"***","AccessKey":"***","sessionKey":"***","stripe_apikey":"***","x-apikey":"***"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Redact(tc.input); got != tc.want {
				t.Errorf("Redact() = %q, want %q", got, tc.want)
			}
			if got := RedactSharedSecrets(tc.input, "***"); got != tc.want {
				t.Errorf("RedactSharedSecrets() = %q, want %q", got, tc.want)
			}
			if kind, line, ok := FindSharedSecret(tc.input); !ok || kind != "JSON secret" || line != 1 {
				t.Errorf("FindSharedSecret() = %q, %d, %v; want JSON secret, 1, true", kind, line, ok)
			}
		})
	}
}

func TestDisplayToolInputRedactsCompoundSecretKeys(t *testing.T) {
	display := DisplayToolInput(json.RawMessage(`{"db_admin_password":"V","github_api_token":"V","2fa_token":"V","db.admin_password":"V","privatekey":"V","PrivateKey":"V","accesskey":"V","AccessKey":"V","sessionKey":"V","stripe_apikey":"V","x-apikey":"V"}`))
	if strings.Contains(display, `"V"`) {
		t.Fatalf("compound secret-key values reached display: %q", display)
	}
	for _, key := range []string{"db_admin_password", "github_api_token", "2fa_token", "db.admin_password", "privatekey", "PrivateKey", "accesskey", "AccessKey", "sessionKey", "stripe_apikey", "x-apikey"} {
		if !strings.Contains(display, key) {
			t.Fatalf("display lost key %q: %q", key, display)
		}
	}
}

func TestSharedSecretPatternsPreserveNonSecrets(t *testing.T) {
	for _, tc := range []struct{ name, value string }{
		{name: "bearer authentication", value: "Bearer authentication"},
		{name: "basic authentication", value: "Basic authentication"},
		{name: "basic realm", value: "Basic realm"},
		{name: "bearer placeholder", value: "Bearer <token>"},
		{name: "bearer variable", value: "Bearer $TOKEN"},
		{name: "short access key", value: "AKIAEXAMPLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactSharedSecrets(tc.value, "***"); got != tc.value {
				t.Errorf("RedactSharedSecrets() = %q, want unchanged %q", got, tc.value)
			}
			if kind, line, ok := FindSharedSecret(tc.value); ok {
				t.Errorf("FindSharedSecret() = %q, %d, true; want no warning", kind, line)
			}
		})
	}
}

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
		{name: "short bearer or basic token", value: "Bearer " + testenv.FakeToken("", 7) + "1", wantKind: "bearer/basic token", wantLine: 1},
		{name: "capitalized bearer word", value: "Bearer Authentication", wantKind: "bearer/basic token", wantLine: 1},
		{name: "embedded access key", value: "key_" + testenv.FakeToken("AKIA", 16), wantKind: "token", wantLine: 1},
		{name: "overlong access key", value: testenv.FakeToken("AKIA", 17), wantKind: "token", wantLine: 1},
		{name: "access key in base64-like text", value: "prefix_" + testenv.FakeToken("AKIA", 16) + "_suffix", wantKind: "token", wantLine: 1},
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
