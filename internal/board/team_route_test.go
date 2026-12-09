package board

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTeamAliasUsesTheTokenAndKeepsTheSessionFragment(t *testing.T) {
	const token, host = "example-token", "example.test"
	l := &Live{page: []byte("token-protected page")}
	h := l.Handler(token, host)
	// http.NewRequest retains the client-side fragment. The real HTTP
	// request path contains only /team.
	initial, err := http.NewRequest(http.MethodGet, "http://"+host+"/team#team--alpha", nil)
	if err != nil {
		t.Fatal(err)
	}
	redirect := httptest.NewRecorder()
	h.ServeHTTP(redirect, initial)
	if redirect.Code != http.StatusTemporaryRedirect || redirect.Header().Get("Location") != "/"+token+"/team" {
		t.Fatalf("Team alias = %d, location %q", redirect.Code, redirect.Header().Get("Location"))
	}
	location, err := redirect.Result().Location()
	if err != nil || location.Fragment != "" {
		t.Fatalf("redirect suppresses the original session fragment: %q", location.Fragment)
	}
	target := httptest.NewRequest(http.MethodGet, "http://"+host+redirect.Header().Get("Location"), nil)
	// HTTP redirects inherit the original fragment when Location omits it.
	target.URL.Fragment = initial.URL.Fragment
	page := httptest.NewRecorder()
	h.ServeHTTP(page, target)
	if page.Code != http.StatusOK || page.Body.String() != "token-protected page" {
		t.Fatalf("anchored Team page = %d, %q", page.Code, page.Body.String())
	}
}

func TestTeamAliasDoesNotRedirectToAnExternalHostWithoutAToken(t *testing.T) {
	const host = "example.test"
	h := (&Live{}).Handler("", host)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://"+host+"/team", nil))
	if response.Code != http.StatusNotFound || response.Header().Get("Location") != "" {
		t.Fatalf("untokened Team alias = %d, location %q", response.Code, response.Header().Get("Location"))
	}
}
