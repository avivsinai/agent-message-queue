package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	"github.com/avivsinai/agent-message-queue/internal/sessionpin"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"golang.org/x/term"
)

const (
	// localhostName is the page host whose keys sign on this computer.
	localhostName = "localhost"

	passkeyPageLimit = 2 * time.Minute
	passkeyCodeLimit = 2 * time.Minute

	passkeyUsage = `Usage: amq-board passkey add [--address <https origin>] [--name <name>]
       amq-board passkey list
       amq-board passkey remove <name>
       amq-board passkey status [--json]

Manage the passkeys that sign board Allow and one-way answers. They are kept in
~/.amq/passkeys.json and work in every project of this account.
add opens a one-time page that creates the key and shows a 6-digit code. Type
the code in the terminal to register the key. add and remove require an owner
terminal. A running board uses the change at the next signature.
A key signs only on the host that made it: localhost, or with --address the
private HTTPS address of a running board (amq-board serve --proxy-origin). For
an address, add prints the link and its QR code for the phone.
`
)

func runPasskey(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, passkeyUsage)
		return exitUsage
	}
	if err := passkeyCommand(context.Background(), args, stdin, stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(os.Stderr, passkeyUsage)
			return 0
		}
		fmt.Fprintln(os.Stderr, "amq-board passkey:", err)
		return exitcode.GetExitCode(err)
	}
	return 0
}

func passkeyCommand(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	flags := flag.NewFlagSet("amq-board passkey "+args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	name, address, asJSON, operands := "", "", false, 0
	switch args[0] {
	case "add":
		flags.StringVar(&name, "name", "", "name of the new key")
		flags.StringVar(&address, "address", "", "private https://host[:port] address of a running board that the key signs on")
	case "status":
		flags.BoolVar(&asJSON, "json", false, "print the status as JSON")
	case "remove":
		operands = 1
	case "list":
	case "-h", "--help", "help":
		return flag.ErrHelp
	default:
		return exitcode.UsageError("usage: amq-board passkey add|list|remove|status")
	}
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return err
	} else if err != nil {
		return exitcode.UsageError("%v; run 'amq-board passkey --help'", err)
	}
	if flags.NArg() != operands {
		return exitcode.UsageError("wrong number of arguments; run 'amq-board passkey --help'")
	}
	file, err := passkey.OwnerFile()
	if err != nil {
		return err
	}
	switch args[0] {
	case "add":
		if err := requireOwnerTerminal(stdin, stdout); err != nil {
			return err
		}
		address, err := passkeyAddress(address)
		if err != nil {
			return err
		}
		// A closed or interrupted terminal withdraws the link.
		ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
		defer stop()
		return addPasskey(ctx, file, name, address, stdin, stdout)
	case "remove":
		if err := requireOwnerTerminal(stdin, stdout); err != nil {
			return err
		}
		removed, err := file.Remove(flags.Arg(0))
		if errors.Is(err, passkey.ErrNoSuchKey) {
			return exitcode.NotFoundError("%v; run 'amq-board passkey list'", err)
		}
		if err != nil {
			return err
		}
		if _, err = fmt.Fprintf(stdout, "Removed passkey %q. Fingerprint: %s\n", removed.Name, removed.ShortFingerprint()); err != nil {
			return err
		}
		if removed.Host != localhostName {
			_, err = fmt.Fprintln(stdout, "Pages already open keep working until a cold start of the board. Run 'amq-board service restart'.")
		}
		return err
	case "list":
		keys, err := file.Keys()
		if err == nil && len(keys) == 0 {
			_, err = fmt.Fprintf(stdout, "No passkey is registered. Run '%s'.\n", passkeyAddCommand)
		}
		if err != nil {
			return err
		}
		return listPasskeys(keys, stdout)
	default:
		addresses, err := proxyAddresses()
		if err != nil {
			return err
		}
		return passkeyStatus(file, addresses, asJSON, runtime.GOOS == "darwin", stdout)
	}
}

func listPasskeys(keys []passkey.Registered, stdout io.Writer) error {
	for _, key := range keys {
		if _, err := fmt.Fprintf(stdout, "%s  host=%s  fingerprint=%s  created=%s\n", key.Name, key.Host, key.ShortFingerprint(), key.Created.Format(time.RFC3339)); err != nil {
			return err
		}
	}
	return nil
}

// passkeyHostStatus is the state of the keys of one page host.
type passkeyHostStatus struct {
	Host  string   `json:"host"`
	State string   `json:"state"`
	Keys  []string `json:"keys"`
}

// passkeyStatus prints the state of localhost, of the private addresses of the
// running boards and of every other host with a key. A damaged file is an
// error with its path, and the JSON names that reason too: unlike the board
// page, this output stays in the terminal. A keychainHost can still hold a key
// of a release that did not have the file.
func passkeyStatus(file passkey.File, addresses []string, asJSON, keychainHost bool, stdout io.Writer) error {
	type report struct {
		passkey.Status
		Hosts []passkeyHostStatus `json:"hosts,omitempty"`
	}
	keys, err := file.Keys()
	if err != nil {
		if !asJSON {
			return err
		}
		status := passkey.StatusOf(nil, err)
		status.Detail = err.Error()
		return errors.Join(err, json.NewEncoder(stdout).Encode(report{Status: status}))
	}
	hosts, add := []string{localhostName}, map[string]string{localhostName: passkeyAddCommand}
	for _, address := range addresses {
		hosts = append(hosts, addressHost(address))
		add[addressHost(address)] = passkeyAddCommand + " --address " + address
	}
	for _, key := range keys {
		hosts = append(hosts, key.Host)
	}
	var status passkey.Status
	var states []passkeyHostStatus
	for _, host := range hosts {
		if slices.ContainsFunc(states, func(state passkeyHostStatus) bool { return state.Host == host }) {
			continue
		}
		names, own := []string{}, []passkey.Registered{}
		for _, key := range keys {
			if key.Host == host {
				names, own = append(names, key.Name), append(own, key)
			}
		}
		current := passkey.StatusOf(own, nil)
		if host == localhostName {
			status = current
		}
		states = append(states, passkeyHostStatus{Host: host, State: current.State, Keys: names})
	}
	if asJSON {
		return json.NewEncoder(stdout).Encode(report{status, states})
	}
	for _, state := range states {
		line := fmt.Sprintf("Passkey for %s: %s", state.Host, state.State)
		if len(state.Keys) != 0 {
			line += " (" + strings.Join(state.Keys, ", ") + ")"
		} else {
			line += ". Run '" + add[state.Host] + "'."
		}
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return err
		}
	}
	if len(states[0].Keys) != 0 || !keychainHost {
		return nil
	}
	_, err = fmt.Fprintln(stdout, "A passkey that an older release kept in the macOS Keychain is not used: register once again.")
	return err
}

// requireOwnerTerminal refuses agent sessions, seat identities and pipes. The
// keys belong to the account and not to one queue, so a root pin of the shell
// does not matter here.
func requireOwnerTerminal(stdin io.Reader, stdout io.Writer) error {
	if err := ownerproof.GuardWrite(os.Getenv(sessionpin.EnvRoot), thread.HumanHandle); err != nil {
		return err
	}
	input, inputOK := stdin.(*os.File)
	output, outputOK := stdout.(*os.File)
	if !inputOK || !outputOK || !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(output.Fd())) {
		return errors.New("passkey changes require an interactive owner terminal")
	}
	return nil
}

// addPasskey runs one ceremony: the page creates a key, and the owner proves
// with the page's code that the key is the one of this terminal's page. The
// key is stored only after the code matches. With an address, the running board
// of that address shows the page to the phone.
func addPasskey(ctx context.Context, file passkey.File, name, address string, stdin io.Reader, stdout io.Writer) error {
	keys, err := file.Keys()
	if err != nil {
		return err
	}
	if name == "" {
		name = freePasskeyName(keys)
	}
	if err := errors.Join(passkey.ValidateName(name), passkey.NameFree(keys, name)); err != nil {
		return exitcode.UsageError("%v", err)
	}
	page, listeners, err := newPasskeyPage(name, address, keys)
	if err != nil {
		return err
	}
	srv := newPasskeyHTTPServer(page)
	for _, listener := range listeners {
		go func() { _ = srv.Serve(listener) }()
	}
	defer shutdownPasskeyHTTPServer(srv, 5*time.Second)
	if address == "" {
		_, err = fmt.Fprintf(stdout, "Open %s in a browser on this computer and create the passkey %q.\n", page.url(), name)
	} else {
		var withdraw func()
		withdraw, err = publishPasskeyCeremony(page, listeners[0].Addr().(*net.TCPAddr).Port, page.deadline.Add(passkeyCodeLimit))
		if err != nil {
			return err
		}
		defer withdraw()
		var code string
		if code, err = qrText(page.url()); err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "Open %s on the phone, or scan the code, and create the passkey %q.\n%s", page.url(), name, code)
	}
	if err != nil {
		return err
	}
	pageCtx, cancelPage := context.WithDeadline(ctx, page.deadline)
	defer cancelPage()
	select {
	case <-page.created:
	case <-pageCtx.Done():
		if ctx.Err() != nil {
			return errors.New("the command was stopped; nothing was stored")
		}
		return errors.New("no passkey was created in time; nothing was stored")
	}
	key, code := page.result()
	if _, err := fmt.Fprint(stdout, "Type the 6-digit code that the page shows: "); err != nil {
		return err
	}
	codeCtx, cancelCode := context.WithTimeout(ctx, passkeyCodeLimit)
	defer cancelCode()
	typed, err := readPasskeyCode(codeCtx, stdin)
	if err != nil {
		return fmt.Errorf("no code was typed; nothing was stored: %w", err)
	}
	// Spaces only group the digits; every other difference ends the ceremony.
	typed = strings.Join(strings.Fields(typed), "")
	if subtle.ConstantTimeCompare([]byte(typed), []byte(code)) != 1 {
		return fmt.Errorf("the code does not match the page; nothing was stored. Run '%s' again", page.command())
	}
	registered := passkey.Register(name, key, time.Now())
	if err := file.Add(registered); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(stdout, "Registered passkey %q for %s. Fingerprint: %s\n", name, registered.Host, registered.ShortFingerprint()); err != nil || address != "" {
		return err
	}
	// The key is stored: a failed search for running boards only drops the hint.
	addresses, _ := proxyAddresses()
	for _, address := range addresses {
		if _, err := fmt.Fprintf(stdout, "To sign on the phone, run: %s --address %s\n", passkeyAddCommand, address); err != nil {
			return err
		}
	}
	return nil
}

func freePasskeyName(keys []passkey.Registered) string {
	for number := 1; ; number++ {
		name := fmt.Sprintf("passkey-%d", number)
		if passkey.NameFree(keys, name) == nil {
			return name
		}
	}
}

// readPasskeyCode returns the first line that is not blank.
func readPasskeyCode(ctx context.Context, stdin io.Reader) (string, error) {
	type input struct {
		line string
		err  error
	}
	read := make(chan input, 1)
	go func() {
		reader := bufio.NewReader(io.LimitReader(stdin, 256))
		for {
			line, err := reader.ReadString('\n')
			if line = strings.TrimSpace(line); line != "" || err != nil {
				read <- input{line, err}
				return
			}
		}
	}()
	select {
	case got := <-read:
		if got.line == "" {
			return "", got.err
		}
		return got.line, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// passkeyCode is the short check value of one ceremony. A key from another
// browser gives another code, so a leaked link cannot register it.
func passkeyCode(challenge []byte, key passkey.Key) (string, error) {
	public, err := base64.RawURLEncoding.DecodeString(key.SPKI)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append(slices.Clone(challenge), public...))
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(sum[:8])%1_000_000), nil
}

// passkeyPage serves one registration. The first valid key is frozen and the
// link takes no other. The address is empty for a page on localhost.
type passkeyPage struct {
	name      string
	address   string
	exclude   []string
	challenge []byte
	userID    []byte
	host      string
	token     string
	nonce     string
	deadline  time.Time
	now       func() time.Time
	created   chan struct{}

	mu   sync.Mutex
	key  passkey.Key
	code string
}

func newPasskeyPage(name, address string, keys []passkey.Registered) (*passkeyPage, []net.Listener, error) {
	random := make([]byte, 64)
	if _, err := rand.Read(random); err != nil {
		return nil, nil, err
	}
	token, err := randomToken()
	if err != nil {
		return nil, nil, err
	}
	nonce, err := randomToken()
	if err != nil {
		return nil, nil, err
	}
	var listeners []net.Listener
	host := strings.TrimPrefix(address, "https://")
	if address == "" {
		listeners, host, err = listenPasskeyPage()
	} else {
		// Only the board connects here, and it uses this address.
		var listener net.Listener
		listener, err = listenServe(0)
		listeners = []net.Listener{listener}
	}
	if err != nil {
		return nil, nil, err
	}
	// A fresh user handle keeps an older key of the password manager.
	page := &passkeyPage{name: name, address: address, exclude: []string{}, challenge: random[:32], userID: random[32:], host: host, token: token, nonce: nonce,
		deadline: time.Now().Add(passkeyPageLimit), now: time.Now, created: make(chan struct{})}
	for _, key := range keys {
		if key.Host == page.rpID() {
			page.exclude = append(page.exclude, key.CredentialID)
		}
	}
	return page, listeners, nil
}

func (p *passkeyPage) origin() string {
	if p.address != "" {
		return p.address
	}
	return "http://" + p.host
}

// rpID is the page host that the key belongs to.
func (p *passkeyPage) rpID() string {
	if p.address != "" {
		return addressHost(p.address)
	}
	return localhostName
}

// path is the one path of the ceremony, for GET and POST.
func (p *passkeyPage) path() string {
	if p.address != "" {
		return passkeyAddressPath + p.token
	}
	return "/" + p.token + "/"
}

func (p *passkeyPage) url() string { return p.origin() + p.path() }

func (p *passkeyPage) command() string {
	if p.address != "" {
		return passkeyAddCommand + " --address " + p.address
	}
	return passkeyAddCommand
}

func (p *passkeyPage) result() (passkey.Key, string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.key, p.code
}

func newPasskeyHTTPServer(p *passkeyPage) *http.Server {
	return &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Second}
}

func shutdownPasskeyHTTPServer(srv *http.Server, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close()
	}
}

// listenPasskeyPage takes a free port on every localhost address. A computer
// without IPv6 has one address; a [::1] port held by another program refuses.
func listenPasskeyPage() ([]net.Listener, string, error) {
	v4, err := listenServe(0)
	if err != nil {
		return nil, "", err
	}
	host, err := servePublicHost(v4.Addr().String())
	if err != nil {
		_ = v4.Close()
		return nil, "", err
	}
	v6, err := listenLocalhostIPv6(v4.Addr().String())
	if err != nil {
		_ = v4.Close()
		return nil, "", fmt.Errorf("localhost IPv6 port unavailable; passkey page refused: %w", err)
	}
	if v6 == nil {
		return []net.Listener{v4}, host, nil
	}
	return []net.Listener{v4, v6}, host, nil
}

func (p *passkeyPage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	page := r.Method == http.MethodGet && r.URL.Path == p.path()
	if page && p.address == "" && loopbackLiteral(p.host, r.Host) {
		// The key works only on the host name that the page has.
		http.Redirect(w, r, p.url(), http.StatusFound)
		return
	}
	switch {
	case r.Host != p.host:
		http.Error(w, "wrong host", http.StatusForbidden)
	case page:
		if _, code := p.result(); code != "" {
			http.Error(w, "This link was used. Run '"+p.command()+"' again for a new one.", http.StatusGone)
			return
		}
		header.Set("Content-Type", "text/html; charset=utf-8")
		header.Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'nonce-%s'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'", p.nonce, p.nonce))
		_, _ = io.WriteString(w, p.html())
	case r.Method == http.MethodPost && r.URL.Path == p.path():
		p.finish(w, r)
	default:
		http.NotFound(w, r)
	}
}

// loopbackLiteral reports whether requested is a literal loopback address on
// the port of host.
func loopbackLiteral(host, requested string) bool {
	_, port, err := net.SplitHostPort(host)
	return err == nil && (requested == net.JoinHostPort("127.0.0.1", port) || requested == net.JoinHostPort("::1", port))
}

// finish verifies one registration and answers with its code. Only a valid
// key uses the link.
func (p *passkeyPage) finish(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Origin") != p.origin() {
		http.Error(w, "wrong origin", http.StatusForbidden)
		return
	}
	var wire struct {
		ClientData  []byte `json:"client_data_json"`
		Attestation []byte `json:"attestation_object"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&wire); err != nil {
		http.Error(w, "unreadable registration", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.code != "" {
		http.Error(w, "this link was used", http.StatusConflict)
		return
	}
	if !p.now().Before(p.deadline) {
		http.Error(w, "the time limit of this link is over", http.StatusForbidden)
		return
	}
	key, err := passkey.VerifyRegistration(p.challenge, p.rpID(), p.origin(), wire.ClientData, wire.Attestation)
	if err != nil {
		http.Error(w, "the passkey was refused: "+err.Error(), http.StatusForbidden)
		return
	}
	code, err := passkeyCode(p.challenge, key)
	if err != nil {
		http.Error(w, "the passkey was refused", http.StatusForbidden)
		return
	}
	p.key, p.code = key, code
	close(p.created)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code})
}

const passkeyPageHTML = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark"><title>AMQ Board passkey</title>
<style nonce="NONCE">body{font:1rem/1.5 system-ui,sans-serif;max-width:36rem;margin:3rem auto;padding:0 1rem}button{font:inherit;padding:.5rem 1rem}#code{font:600 2.5rem/1.2 ui-monospace,monospace;letter-spacing:.15em;margin:.5rem 0}</style></head>
<body><main><h1>Create the board passkey</h1><p>The passkey signs one-way answers on the AMQ board.</p>
<button id="create">Create passkey</button><p id="status" role="status"></p><p id="code"></p></main>
<script nonce="NONCE">
const config = CONFIG;
const report = document.getElementById("status"), button = document.getElementById("create");
const bytes = (text) => Uint8Array.from(atob(text), (char) => char.charCodeAt(0));
const base64 = (buffer) => btoa(String.fromCharCode(...new Uint8Array(buffer)));
button.onclick = async () => {
  if (!window.PublicKeyCredential) { report.textContent = "This browser has no passkey support. Open the link in Safari or Chrome."; return; }
  button.disabled = true;
  let created;
  try {
    created = await navigator.credentials.create({publicKey: {
      challenge: bytes(config.challenge), rp: {id: config.host, name: "AMQ Board"},
      user: {id: bytes(config.user), name: config.name, displayName: "AMQ Board: " + config.name},
      pubKeyCredParams: config.algorithms.map((alg) => ({type: "public-key", alg})),
      excludeCredentials: config.exclude.map((id) => ({type: "public-key", id: bytes(id)})),
      authenticatorSelection: {userVerification: "required", residentKey: "discouraged"},
      attestation: "none", timeout: 120000}});
  } catch (error) {
    button.disabled = false;
    report.textContent = error.name === "InvalidStateError" ? "This device already has a registered passkey. Use another device or security key." :
      "Not created: " + error.message + " If the page is open inside another app, open the link in Safari or Chrome.";
    return;
  }
  try {
    const response = await fetch(location.pathname, {method: "POST", body: JSON.stringify({client_data_json: base64(created.response.clientDataJSON), attestation_object: base64(created.response.attestationObject)})});
    if (!response.ok) { button.disabled = false; report.textContent = "Not registered: " + await response.text(); return; }
    const result = await response.json();
    button.hidden = true;
    report.textContent = "Type this code in the terminal to register the passkey:";
    document.getElementById("code").textContent = result.code;
  } catch (_) {
    report.textContent = "Not registered: the command in the terminal ended. Run it again.";
  }
};
</script></body></html>`

func (p *passkeyPage) html() string {
	exclude := make([][]byte, 0, len(p.exclude))
	for _, id := range p.exclude {
		if raw, err := base64.RawURLEncoding.DecodeString(id); err == nil {
			exclude = append(exclude, raw)
		}
	}
	// JSON escapes <, > and &, so the values cannot end the script.
	config, _ := json.Marshal(map[string]any{"challenge": p.challenge, "user": p.userID, "host": p.rpID(), "name": p.name,
		"exclude": exclude, "algorithms": []int{passkey.AlgES256, passkey.AlgEdDSA, passkey.AlgRS256}})
	return strings.NewReplacer("NONCE", p.nonce, "CONFIG", string(config)).Replace(passkeyPageHTML)
}
