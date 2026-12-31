package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	authorizePath = "/authorize"
	tokenPath     = "/token"
	registerPath  = "/register"
	mailScope     = "amq:mail"
	maxFormBytes  = 16 << 10
	maxRedirects  = 5
	maxRedirect   = 512
)

// oauthServer lets a hosted client log in with a browser. It is the
// authorization server for the door and for nothing else.
type oauthServer struct {
	door *door
	key  []byte
}

// clientKey signs the client ids, so a registration needs no storage.
func (s *state) clientKey() ([]byte, error) {
	path := filepath.Join(s.dir, "client-key")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err := writePrivate(s.dir, "client-key", rand.Text()+rand.Text()); err != nil {
			return nil, err
		}
	}
	key, err := readOwned(path)
	if err != nil {
		return nil, err
	}
	if len(key) < 32 {
		return nil, errors.New(path + " is damaged; delete it, and each client registers again")
	}
	return key, nil
}

type clientRecord struct {
	Redirects []string `json:"r"`
	Issued    int64    `json:"t"`
}

func (o *oauthServer) sign(payload string) string {
	mac := hmac.New(sha256.New, o.key)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type resolvedClient struct {
	Redirects  []string
	AuthMethod string
	SecretHash string
}

// client resolves either an operator-configured static OAuth client or a
// client id that this door signed during dynamic registration.
func (o *oauthServer) client(id string) (resolvedClient, bool) {
	if id == "" {
		return resolvedClient{}, false
	}
	for _, sc := range o.door.config.Load().OAuthClients {
		if sc.ClientID == id {
			return resolvedClient{
				Redirects:  sc.RedirectURIs,
				AuthMethod: sc.effectiveAuthMethod(),
				SecretHash: sc.SecretHash,
			}, true
		}
	}
	payload, signature, ok := strings.Cut(id, ".")
	if !ok || !hmac.Equal([]byte(o.sign(payload)), []byte(signature)) {
		return resolvedClient{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return resolvedClient{}, false
	}
	var c clientRecord
	if json.Unmarshal(data, &c) != nil {
		return resolvedClient{}, false
	}
	return resolvedClient{Redirects: c.Redirects, AuthMethod: "none"}, true
}

// validScope accepts an omitted scope (defaulting to amq:mail) or explicit
// amq:mail tokens, and rejects duplicate or unknown scopes fail-closed.
func validScope(values []string) bool {
	if len(values) == 0 {
		return true
	}
	if len(values) > 1 {
		return false
	}
	if strings.TrimSpace(values[0]) == "" {
		return true
	}
	for _, tok := range strings.Fields(values[0]) {
		if tok != mailScope {
			return false
		}
	}
	return true
}

func (o *oauthServer) resourceMetadata() *oauthex.ProtectedResourceMetadata {
	cfg := o.door.config.Load()
	return &oauthex.ProtectedResourceMetadata{
		Resource:               cfg.resource(),
		AuthorizationServers:   []string{cfg.Origin},
		ScopesSupported:        []string{mailScope},
		BearerMethodsSupported: []string{"header"},
		ResourceName:           "AMQ mailbox",
	}
}

func (o *oauthServer) serverMetadata(w http.ResponseWriter, _ *http.Request) {
	cfg := o.door.config.Load()
	origin := cfg.Origin
	w.Header().Set("Access-Control-Allow-Origin", "*")
	meta := map[string]any{
		"issuer":                                         origin,
		"authorization_endpoint":                         origin + authorizePath,
		"token_endpoint":                                 origin + tokenPath,
		"scopes_supported":                               []string{mailScope},
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          []string{"none", "client_secret_basic", "client_secret_post"},
		"code_challenge_methods_supported":               []string{"S256"},
		"authorization_response_iss_parameter_supported": true,
	}
	if !cfg.DisableDynamicRegistration {
		meta["registration_endpoint"] = origin + registerPath
	}
	writeJSON(w, http.StatusOK, meta)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func oauthError(w http.ResponseWriter, code, description string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": code, "error_description": description})
}

// validRedirect accepts an HTTPS address, or plain HTTP on the client's own
// machine.
func validRedirect(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > maxRedirect || u.Host == "" || u.User != nil || u.Fragment != "" || strings.ContainsAny(raw, " ;,'\"#") {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	ip, err := netip.ParseAddr(u.Hostname())
	return u.Scheme == "http" && (u.Hostname() == "localhost" || err == nil && ip.IsLoopback())
}

func (o *oauthServer) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Redirects []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFormBytes)).Decode(&in); err != nil {
		oauthError(w, "invalid_client_metadata", "the body must be client metadata in JSON")
		return
	}
	if len(in.Redirects) == 0 || len(in.Redirects) > maxRedirects || !allValid(in.Redirects) {
		oauthError(w, "invalid_redirect_uri", "give 1 to 5 redirect_uris with https, or http on localhost")
		return
	}
	issued := time.Now().Unix()
	data, _ := json.Marshal(clientRecord{Redirects: in.Redirects, Issued: issued})
	payload := base64.RawURLEncoding.EncodeToString(data)
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  payload + "." + o.sign(payload),
		"client_id_issued_at":        issued,
		"redirect_uris":              in.Redirects,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
	})
}

func allValid(redirects []string) bool {
	return !slices.ContainsFunc(redirects, func(raw string) bool { return !validRedirect(raw) })
}

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html lang="en">
<meta charset="utf-8">
<meta name="viewport" content="width=device-width">
<title>AMQ mailbox login</title>
<style>
body { font: 1rem/1.5 system-ui, sans-serif; max-width: 30rem; margin: 4rem auto; padding: 0 1rem; color-scheme: light dark }
input, button { font: inherit; padding: .5rem; box-sizing: border-box; width: 100%; margin-top: .5rem }
.error { color: #c22 }
</style>
<h1>AMQ mailbox login</h1>
{{if .Refused}}<p class="error">{{.Refused}}</p>{{end}}
{{if .Target}}<p>The program at <strong>{{.Target}}</strong> asks for one mailbox. It can then read, answer and send mail as that agent.</p>
<p>Type the login code only if you started this login.</p>
<form method="post">
<label for="code">Login code</label>
<input id="code" name="code" required autofocus autocomplete="off" autocapitalize="none" spellcheck="false">
<button>Give access</button>
</form>{{end}}
</html>
`))

type loginView struct {
	Refused string
	Target  string
}

func renderLogin(w http.ResponseWriter, status int, redirect *url.URL, refused string) {
	formAction := "'self'"
	view := loginView{Refused: refused}
	if redirect != nil {
		view.Target = redirect.Host
		formAction += " " + redirect.Scheme + "://" + redirect.Host
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'; form-action "+formAction)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "same-origin")
	w.WriteHeader(status)
	_ = loginPage.Execute(w, view)
}

// authorize shows the login form and takes the login code from it. The request
// parameters stay in the address; the login code is only in the posted form.
func (o *oauthServer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	client, ok := o.client(q.Get("client_id"))
	target := q.Get("redirect_uri")
	redirect, err := url.Parse(target)
	if !ok || err != nil || !slices.Contains(client.Redirects, target) {
		renderLogin(w, http.StatusBadRequest, nil, "The program that sent you here is not registered with this address.")
		return
	}
	cfg := o.door.config.Load()
	back := func(values url.Values) {
		out := *redirect
		merged := out.Query()
		for key, value := range values {
			merged[key] = value
		}
		merged.Set("iss", cfg.Origin)
		if state := q.Get("state"); state != "" {
			merged.Set("state", state)
		}
		out.RawQuery = merged.Encode()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		http.Redirect(w, r, out.String(), http.StatusSeeOther)
	}
	refuse := func(code, description string) {
		back(url.Values{"error": {code}, "error_description": {description}})
	}
	challenge := q.Get("code_challenge")
	switch {
	case q.Get("response_type") != "code":
		refuse("unsupported_response_type", "response_type must be code")
		return
	case q.Get("code_challenge_method") != "S256" || len(challenge) != base64.RawURLEncoding.EncodedLen(sha256.Size):
		refuse("invalid_request", "PKCE with S256 is required")
		return
	case len(q["resource"]) != 1 || q.Get("resource") != cfg.resource():
		refuse("invalid_target", "resource must be "+cfg.resource())
		return
	case !validScope(q["scope"]):
		refuse("invalid_scope", "scope must be "+mailScope)
		return
	}
	if r.Method != http.MethodPost {
		renderLogin(w, http.StatusOK, redirect, "")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		renderLogin(w, http.StatusBadRequest, redirect, "The form was not complete.")
		return
	}
	typed := strings.ToLower(strings.TrimSpace(r.PostForm.Get("code")))
	name, ok := secretName(typed)
	if !ok {
		renderLogin(w, http.StatusUnauthorized, redirect, "This login code is not valid.")
		return
	}
	code := newSecret(name)
	err = o.door.state.updateSeat(r.Context(), name, cfg, func(s *seat) error {
		now := time.Now()
		if !s.LoginCode.matches(hashSecret(typed), now) {
			return errRevoked
		}
		s.LoginCode = nil
		s.AuthCode = &authCode{
			expiring: expiring{Hash: hashSecret(code), Expires: now.Add(authCodeLife)},
			Client:   hashSecret(q.Get("client_id")), Redirect: target, Challenge: challenge,
		}
		return nil
	})
	switch {
	case errors.Is(err, errRevoked):
		renderLogin(w, http.StatusUnauthorized, redirect, "This login code is not valid.")
	case err != nil:
		o.door.log.Printf("authorize %s: %v", name, err)
		renderLogin(w, http.StatusInternalServerError, redirect, "The door could not complete the login. Try again.")
	default:
		back(url.Values{"code": {code}})
	}
}

// validVerifier matches a PKCE verifier: 43 to 128 unreserved characters.
var validVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)

// authenticateTokenClient authenticates the OAuth client on POST /token using
// HTTP Basic Auth (client_secret_basic), form secret (client_secret_post), or
// public PKCE (none), strictly enforcing the client's registered auth method.
func (o *oauthServer) authenticateTokenClient(w http.ResponseWriter, r *http.Request, form url.Values) (string, bool) {
	hasAuthHeader := r.Header.Get("Authorization") != ""
	basicID, basicSecret, hasBasic := r.BasicAuth()
	if hasAuthHeader && !hasBasic {
		w.Header().Set("WWW-Authenticate", `Basic realm="amq-door"`)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "invalid Authorization header"})
		return "", false
	}
	if hasBasic {
		var err error
		if basicID, err = url.QueryUnescape(basicID); err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="amq-door"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "invalid Basic client_id encoding"})
			return "", false
		}
		if basicSecret, err = url.QueryUnescape(basicSecret); err != nil {
			w.Header().Set("WWW-Authenticate", `Basic realm="amq-door"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "invalid Basic client_secret encoding"})
			return "", false
		}
	}
	if len(form["client_id"]) > 1 || len(form["client_secret"]) > 1 {
		oauthError(w, "invalid_request", "duplicate client parameter")
		return "", false
	}
	formID := form.Get("client_id")
	_, hasFormSecret := form["client_secret"]
	if hasBasic && hasFormSecret {
		oauthError(w, "invalid_request", "use only one client authentication method")
		return "", false
	}
	if hasBasic && formID != "" && formID != basicID {
		oauthError(w, "invalid_request", "client_id in Authorization header and body do not match")
		return "", false
	}
	clientID := formID
	if hasBasic {
		clientID = basicID
	}
	rec, ok := o.client(clientID)
	if !ok {
		if hasBasic {
			w.Header().Set("WWW-Authenticate", `Basic realm="amq-door"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "the client is not registered"})
			return "", false
		}
		oauthError(w, "invalid_client", "the client is not registered")
		return "", false
	}
	switch rec.AuthMethod {
	case "none":
		if hasBasic || hasFormSecret {
			oauthError(w, "invalid_client", "this client does not use a client_secret")
			return "", false
		}
	case "client_secret_basic":
		if !hasBasic || basicSecret == "" || !equalHash(rec.SecretHash, hashSecret(basicSecret)) {
			w.Header().Set("WWW-Authenticate", `Basic realm="amq-door"`)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "invalid client credentials"})
			return "", false
		}
	case "client_secret_post":
		formSecret := form.Get("client_secret")
		if hasBasic || !hasFormSecret || formSecret == "" || !equalHash(rec.SecretHash, hashSecret(formSecret)) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_client", "error_description": "invalid client credentials"})
			return "", false
		}
	default:
		oauthError(w, "invalid_client", "unsupported client authentication method")
		return "", false
	}
	return clientID, true
}

// token changes an authorization code or a refresh token into new tokens.
func (o *oauthServer) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFormBytes)
	if err := r.ParseForm(); err != nil {
		oauthError(w, "invalid_request", "the body must be a form")
		return
	}
	form := r.PostForm
	cfg := o.door.config.Load()
	clientID, ok := o.authenticateTokenClient(w, r, form)
	if !ok {
		return
	}
	if resource, given := form["resource"]; given && !slices.Equal(resource, []string{cfg.resource()}) {
		oauthError(w, "invalid_target", "resource must be "+cfg.resource())
		return
	}
	if !validScope(form["scope"]) {
		oauthError(w, "invalid_scope", "scope must be "+mailScope)
		return
	}
	client := hashSecret(clientID)
	var presented, access, refresh string
	var redeem func(s *seat, now time.Time) error
	ended := false
	switch form.Get("grant_type") {
	case "authorization_code":
		if verifier := form["code_verifier"]; len(verifier) != 1 || !validVerifier.MatchString(verifier[0]) {
			oauthError(w, "invalid_request", "give one code_verifier of 43 to 128 unreserved characters")
			return
		}
		presented = form.Get("code")
		verifier := sha256.Sum256([]byte(form.Get("code_verifier")))
		challenge := base64.RawURLEncoding.EncodeToString(verifier[:])
		redeem = func(s *seat, now time.Time) error {
			a := s.AuthCode
			if a == nil || !a.matches(hashSecret(presented), now) || a.Client != client || a.Redirect != form.Get("redirect_uri") || !equalHash(a.Challenge, challenge) {
				return errRevoked
			}
			s.AuthCode = nil
			s.Grant, refresh = newGrant(s.Name, client, now)
			return nil
		}
	case "refresh_token":
		presented = form.Get("refresh_token")
		redeem = func(s *seat, now time.Time) (err error) {
			refresh, ended, err = s.refresh(presented, client, now)
			return err
		}
	default:
		oauthError(w, "unsupported_grant_type", "use authorization_code or refresh_token")
		return
	}
	name, ok := secretName(presented)
	if !ok {
		oauthError(w, "invalid_grant", "the grant is not valid")
		return
	}
	err := o.door.state.updateSeat(r.Context(), name, cfg, func(s *seat) error {
		now := time.Now()
		if err := redeem(s, now); err != nil {
			return err
		}
		if !ended {
			access = s.Grant.addAccess(name, now)
		}
		return nil
	})
	switch {
	case errors.Is(err, errRevoked) || err == nil && ended:
		if ended {
			o.door.log.Printf("a refresh token of %s that is not the current one came back; its login ended", name)
		}
		oauthError(w, "invalid_grant", "the grant is not valid")
	case err != nil:
		o.door.log.Printf("token for %s: %v", name, err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
	default:
		o.door.bearers.accept(login{name: name, hash: hashSecret(access)})
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token": access, "token_type": "Bearer", "expires_in": int(accessLife.Seconds()), "refresh_token": refresh, "scope": mailScope,
		})
	}
}
