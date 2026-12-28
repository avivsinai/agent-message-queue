package board

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProxyOriginServesAndAnswersOnlyOnItsExactHost(t *testing.T) {
	const host, proxy = "localhost:4100", "https://mac.example.ts.net"
	answered := 0
	live := &Live{WriteToken: "write", ProxyOrigin: proxy, page: []byte("page"), paneJSON: []byte("{}"),
		Dialog: func(context.Context, AnswerRequest) AnswerResult {
			answered++
			return AnswerResult{ID: "receipt", OK: true}
		}}
	handler := live.Handler("read", host)
	answer := `{"action":"dialog.answer","item":"request","expect":"sha256:` + strings.Repeat("0", 64) + `","option":"Deny"}`
	for _, tc := range []struct {
		name, method, host, path, origin string
		want                             int
		body                             string
	}{
		{"proxy page", "GET", "mac.example.ts.net", "/read/", "", 200, "page"},
		{"token still needed", "GET", "mac.example.ts.net", "/other/", "", 404, ""},
		{"other host", "GET", "evil.example.ts.net", "/read/", "", 403, "forbidden host"},
		{"other port", "GET", "mac.example.ts.net:8443", "/read/", "", 403, "forbidden host"},
		{"no loopback proof", "GET", "mac.example.ts.net", LoopbackProofPath + "?" + strings.Repeat("a", 64), "", 404, ""},
		{"proxy answer", "POST", "mac.example.ts.net", "/read/actions", proxy, 200, "receipt"},
		{"plain origin on proxy host", "POST", "mac.example.ts.net", "/read/actions", "http://mac.example.ts.net", 403, "authority"},
		{"proxy origin on loopback host", "POST", host, "/read/actions", proxy, 403, "authority"},
		{"loopback answer", "POST", host, "/read/actions", "http://" + host, 200, "receipt"},
		{"signed answer", "POST", "mac.example.ts.net", "/read/signoff/challenge", proxy, 403, SignoffProxyReason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://"+tc.host+tc.path, strings.NewReader(answer))
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-AMQ-Write-Token", "write")
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.want || !strings.Contains(res.Body.String(), tc.body) {
				t.Fatalf("HTTP %d %q, want %d with %q", res.Code, res.Body.String(), tc.want, tc.body)
			}
		})
	}
	if answered != 2 {
		t.Fatalf("answers submitted = %d, want 2", answered)
	}
	live.ProxyOrigin = ""
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "http://mac.example.ts.net/read/", nil))
	if res.Code != http.StatusForbidden {
		t.Fatalf("host without a configured proxy = HTTP %d, want 403", res.Code)
	}
}

func TestParseProxyOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                "",
		"https://Mac.Example.ts.net":      "https://mac.example.ts.net",
		"https://mac.example.ts.net:443":  "https://mac.example.ts.net",
		"https://mac.example.ts.net:8443": "https://mac.example.ts.net:8443",
		// Review finding: a leading zero was kept, so no browser Host matched.
		"https://mac.example.ts.net:08443": "https://mac.example.ts.net:8443",
	} {
		if got, err := ParseProxyOrigin(raw); err != nil || got != want {
			t.Errorf("ParseProxyOrigin(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{
		"http://mac.example.ts.net", "mac.example.ts.net", "https://*.ts.net", "https://mac.example.ts.net/", "https://mac.example.ts.net?x",
		"https://user@mac.example.ts.net", "https://localhost:8765", "https://board.localhost", "https://127.0.0.1:8765", "https://mac.example.ts.net:0", "https://mac.example.ts.net:",
	} {
		if got, err := ParseProxyOrigin(raw); err == nil {
			t.Errorf("ParseProxyOrigin(%q) = %q, want an error", raw, got)
		}
	}
}
