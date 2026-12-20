package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	passkeylock "github.com/avivsinai/agent-message-queue/internal/lock"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
	amqroute "github.com/avivsinai/agent-message-queue/internal/route"
	"github.com/avivsinai/agent-message-queue/internal/thread"
	"golang.org/x/term"
)

const passkeyUsage = `Usage: amq-board passkey register [--session <name>]
       amq-board passkey status [--session <name>] [--json]
       amq-board passkey remove [--session <name>] [--lost]

Register or remove the passkey for board Allow and one-way answers.
Registration and normal removal require the current authenticator. Lost-key
recovery requires --lost and typing LOST. Every write requires an owner terminal
and typed confirmation on that terminal.
`

func runPasskey(args []string, stdin io.Reader, stdout io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, passkeyUsage)
		return exitUsage
	}
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board passkey:", err)
		return exitGeneral
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute+10*time.Second)
	defer cancel()
	code, err := runPasskeyWithEnv(ctx, args, stdin, stdout, nil, newEnv(dir, execRunner{}))
	if err != nil {
		fmt.Fprintln(os.Stderr, "amq-board passkey:", err)
		return exitcode.GetExitCode(err)
	}
	return code
}

func runPasskeyWithEnv(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer, store passkey.Store, env board.Env) (int, error) {
	switch args[0] {
	case "status":
		flags := flag.NewFlagSet("amq-board passkey status", flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		session := sessionFlag(flags, "resolve the board in this AMQ session")
		asJSON := flags.Bool("json", false, "print the sanitized status as JSON")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
			return exitUsage, errors.New("usage: amq-board passkey status [--session NAME] [--json]")
		}
		route, err := passkeyRoute(ctx, env, *session)
		if err != nil {
			return exitGeneral, err
		}
		if store == nil {
			store = passkey.KeychainStore(passkeyProfile(route.BaseRoot, route.BaseRootID))
		}
		status := passkey.ReadStatus(ctx, store)
		if *asJSON {
			return 0, json.NewEncoder(stdout).Encode(status)
		}
		if status.Fingerprint != "" {
			_, err = fmt.Fprintf(stdout, "Passkey: %s\nRegistered: %s\nFingerprint: %s\n", status.State, status.RegisteredAt, status.Fingerprint)
		} else {
			_, err = fmt.Fprintf(stdout, "Passkey: %s\n%s\n", status.State, status.Detail)
		}
		return 0, err
	case "register", "remove":
		flags := flag.NewFlagSet("amq-board passkey "+args[0], flag.ContinueOnError)
		flags.SetOutput(io.Discard)
		session := sessionFlag(flags, "resolve the board in this AMQ session")
		lost := flags.Bool("lost", false, "remove a lost authenticator after typing LOST")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 || (args[0] == "register" && *lost) {
			return exitUsage, errors.New("usage: amq-board passkey register|remove [--session NAME] [--lost]")
		}
		route, err := passkeyRoute(ctx, env, *session)
		if err != nil {
			return exitGeneral, err
		}
		if err := ownerproof.GuardWrite(route.BaseRoot, thread.HumanHandle); err != nil {
			return 0, err
		}
		if args[0] == "register" {
			realBase, err := filepath.EvalSymlinks(route.BaseRoot)
			if err != nil {
				return exitGeneral, err
			}
			realBase, err = filepath.Abs(realBase)
			if err != nil {
				return exitGeneral, err
			}
			digest := storeDigest(filepath.Join(realBase, "extensions", "board"))
			if record, ok := readServeRecord(serveRecordPath()); ok && record.StoreDigest == digest && boardServeIPv4Only(ctx, record) {
				return exitGeneral, errors.New(board.SignoffIPv4OnlyReason)
			}
		}
		word := "REGISTER"
		if args[0] == "remove" {
			word = "REMOVE"
		}
		if *lost {
			word = "LOST"
		}
		if err := requirePasskeyConsent(word, stdin, stdout); err != nil {
			return exitGeneral, err
		}
		release, err := lockPasskeyMutation(route.BaseRoot)
		if err != nil {
			return exitGeneral, err
		}
		defer release()
		if store == nil {
			store = passkey.KeychainStore(passkeyProfile(route.BaseRoot, route.BaseRootID))
		}
		switch {
		case args[0] == "register":
			m, err := store.Load(ctx)
			switch {
			case err == nil:
				return 0, runPasskeyPageMode(ctx, store, nil, &m.Key, stdout)
			case errors.Is(err, passkey.ErrNoKey):
				return 0, runPasskeyPage(ctx, store, nil, stdout)
			default:
				return exitGeneral, err
			}
		case *lost:
			fingerprint := "unavailable"
			if m, loadErr := store.Load(ctx); loadErr == nil {
				if value, fingerprintErr := passkey.Fingerprint(m.Key); fingerprintErr == nil {
					fingerprint = value
				}
			}
			if err := store.Delete(ctx); err != nil {
				return exitGeneral, err
			}
			log.Printf("amq-board: passkey remove --lost: old SPKI digest %s", fingerprint)
			_, err = fmt.Fprintln(stdout, "Removed the lost board passkey. Deny and terminal answers remain available.")
			return 0, err
		default:
			m, err := store.Load(ctx)
			if err != nil {
				return exitGeneral, err
			}
			return 0, runPasskeyPage(ctx, store, &m.Key, stdout)
		}
	default:
		return exitUsage, errors.New("usage: amq-board passkey register|status|remove")
	}
}

// passkeyProfile names the Keychain account of one owner profile. APFS can
// renumber the disk at a reboot or macOS update, which changes the device
// part of base_root_id, so the name uses the reboot-stable persisted key
// (inode and path), like other saved root state.
func passkeyProfile(baseRoot, baseRootID string) string {
	return fsq.PersistedTreeKey(baseRoot, baseRootID)
}

func passkeyRoute(ctx context.Context, env board.Env, session string) (boardContext, error) {
	amq, err := env.LookPath("amq")
	if err != nil {
		return boardContext{}, errors.New("installed amq unavailable")
	}
	if runner, ok := env.Run.(execRunner); ok {
		runner.amqExe = amq
		env.Run = runner
	}
	selected, err := readBoardRoute(ctx, env, session)
	if err != nil || session == "" {
		return selected, err
	}
	if err := amqroute.ValidateSessionRoot(selected.Root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return boardContext{}, exitcode.NotFoundError("no session named %q in this project", session)
		}
		return boardContext{}, err
	}
	return selected, nil
}

func requirePasskeyConsent(word string, stdin io.Reader, stdout io.Writer) error {
	input, inputOK := stdin.(*os.File)
	output, outputOK := stdout.(*os.File)
	if !inputOK || !outputOK || !term.IsTerminal(int(input.Fd())) || !term.IsTerminal(int(output.Fd())) {
		return errors.New("passkey changes require an interactive owner terminal")
	}
	if word == "LOST" {
		log.Print("WARNING: amq-board passkey remove --lost skips the old-key check")
		if _, err := fmt.Fprint(stdout, "WARNING: --lost skips the old-key check and removes the board passkey without the current authenticator.\n"); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(stdout, "Type %s to change the board passkey: ", word); err != nil {
		return err
	}
	line, err := bufio.NewReader(io.LimitReader(stdin, 32)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(line) == 32 || strings.TrimSpace(line) != word {
		return errors.New("passkey change was not confirmed")
	}
	return nil
}

func lockPasskeyMutation(baseRoot string) (func(), error) {
	dir := filepath.Join(baseRoot, "meta")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	release, ok, err := passkeylock.TryExclusive(filepath.Join(dir, "passkey-mutation.lock"))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("another passkey change is running")
	}
	return release, nil
}

type passkeyPage struct {
	store                passkey.Store
	key                  *passkey.Key
	replaceKey           *passkey.Key
	challenge            []byte
	replacementChallenge []byte
	pendingNew           *passkey.Metadata
	saved                *passkey.Metadata
	userID               []byte
	origin               string
	token                string
	nonce                string
	deadline             time.Time
	now                  func() time.Time
	mu                   sync.Mutex
	used                 bool
	completed            bool
	done                 chan error
}

func runPasskeyPage(ctx context.Context, store passkey.Store, key *passkey.Key, stdout io.Writer) error {
	return runPasskeyPageMode(ctx, store, key, nil, stdout)
}

func runPasskeyPageMode(ctx context.Context, store passkey.Store, key, replaceKey *passkey.Key, stdout io.Writer) error {
	challenge := make([]byte, 32)
	if _, err := rand.Read(challenge); err != nil {
		return err
	}
	token, err := randomToken()
	if err != nil {
		return err
	}
	nonce, err := randomToken()
	if err != nil {
		return err
	}
	userID := make([]byte, 32)
	if _, err := rand.Read(userID); err != nil {
		return err
	}
	listenerKey := key
	if replaceKey != nil {
		listenerKey = replaceKey
	}
	listeners, origin, err := listenPasskeyPage(listenerKey)
	if err != nil {
		return err
	}
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	p := &passkeyPage{store: store, key: key, replaceKey: replaceKey, challenge: challenge, userID: userID, origin: origin,
		token: token, nonce: nonce, deadline: time.Now().Add(2 * time.Minute), now: time.Now, done: make(chan error, 1)}
	srv := newPasskeyHTTPServer(p)
	for _, listener := range listeners {
		go func() { _ = srv.Serve(listener) }()
	}
	defer func() { shutdownPasskeyHTTPServer(srv, 5*time.Second) }()
	if _, err := fmt.Fprintf(stdout, "Open %s/%s/ to confirm with your authenticator.\n", p.origin, p.token); err != nil {
		return err
	}
	timer := time.NewTimer(time.Until(p.deadline))
	defer timer.Stop()
	var stopErr error
	select {
	case err := <-p.done:
		return p.report(ctx, err, stdout)
	case <-ctx.Done():
		stopErr = ctx.Err()
	case <-timer.C:
		stopErr = errors.New("the passkey challenge expired")
	}
	// A POST that passed the deadline check may still hold p.mu and be saving.
	// Close the page under the same lock and report the committed result.
	if p.closePage() {
		return p.report(context.WithoutCancel(ctx), <-p.done, stdout)
	}
	return stopErr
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

// closePage ends the page under p.mu and reports whether a POST already
// committed a result. A POST that takes the lock later is refused.
func (p *passkeyPage) closePage() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	finished := p.completed
	p.completed = true
	return finished
}

func (p *passkeyPage) report(ctx context.Context, resultErr error, stdout io.Writer) error {
	if resultErr != nil {
		return resultErr
	}
	if p.key != nil {
		fingerprint, err := passkey.Fingerprint(*p.key)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(stdout, "Removed the board passkey. Fingerprint: %s\n", fingerprint)
		return err
	}
	if p.saved == nil {
		return errors.New("the passkey save result is missing")
	}
	want, err := passkey.Fingerprint(p.saved.Key)
	if err != nil {
		return err
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	status := passkey.ReadStatus(readCtx, p.store)
	if status.State != "ready" {
		return errors.New("the saved passkey state is unknown; run 'amq-board passkey status --session NAME'")
	}
	if status.Fingerprint != want {
		return errors.New("the Keychain returned a different passkey after saving; check for a duplicate Keychain item")
	}
	_, err = fmt.Fprintf(stdout, "Registered: %s\nFingerprint: %s\n", status.RegisteredAt, status.Fingerprint)
	return err
}

func listenPasskeyPage(key *passkey.Key) ([]net.Listener, string, error) {
	port, origin := "0", ""
	if key != nil {
		parsed, err := url.Parse(key.Origin)
		if err != nil || parsed.Scheme != "http" || parsed.Hostname() != "localhost" || parsed.Port() == "" || parsed.Path != "" {
			return nil, "", errors.New("registered passkey has an invalid loopback origin")
		}
		port, origin = parsed.Port(), key.Origin
	}
	v4, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		return nil, "", err
	}
	port = strconv.Itoa(v4.Addr().(*net.TCPAddr).Port)
	v6, err := net.Listen("tcp6", net.JoinHostPort("::1", port))
	if err != nil {
		if !errors.Is(err, syscall.EADDRNOTAVAIL) && !errors.Is(err, syscall.EAFNOSUPPORT) {
			_ = v4.Close()
			return nil, "", fmt.Errorf("localhost IPv6 listener unavailable; passkey page refused: %w", err)
		}
		log.Printf("amq-board: localhost IPv6 unavailable; using IPv4 only: %v", err)
		if origin == "" {
			origin = "http://localhost:" + port
		}
		return []net.Listener{v4}, origin, nil
	}
	if origin == "" {
		origin = "http://localhost:" + port
	}
	return []net.Listener{v4, v6}, origin, nil
}

func (p *passkeyPage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parsedOrigin, _ := url.Parse(p.origin)
	port := parsedOrigin.Port()
	if r.Host != parsedOrigin.Host && r.Host != net.JoinHostPort("127.0.0.1", port) && r.Host != net.JoinHostPort("::1", port) {
		http.Error(w, "wrong host", http.StatusForbidden)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/"+p.token+"/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'nonce-%s'; style-src 'nonce-%s'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'", p.nonce, p.nonce))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = io.WriteString(w, p.html())
	case r.Method == http.MethodPost && r.URL.Path == "/"+p.token+"/done":
		if r.Header.Get("Origin") != p.origin {
			http.Error(w, "wrong origin", http.StatusForbidden)
			return
		}
		if len(p.challenge) != 32 || !p.now().Before(p.deadline) {
			http.Error(w, "no live CLI-issued challenge", http.StatusForbidden)
			return
		}
		var result map[string]string
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&result); err != nil {
			http.Error(w, "unreadable answer", http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		secondReplacementStep := p.replaceKey != nil && p.pendingNew != nil
		if p.completed || (p.used && !secondReplacementStep) {
			p.mu.Unlock()
			http.Error(w, "this challenge was already used", http.StatusConflict)
			return
		}
		// The body read and the mutex wait can outlive the challenge. Recheck
		// before marking it used or calling the store.
		if len(p.challenge) != 32 || !p.now().Before(p.deadline) {
			p.mu.Unlock()
			http.Error(w, "no live CLI-issued challenge", http.StatusForbidden)
			return
		}
		p.used = true
		var replacementChallenge []byte
		var finishErr error
		if p.replaceKey != nil {
			replacementChallenge, finishErr = p.finishReplacement(result)
		} else {
			finishErr = p.finish(result["client_data_json"], result["attestation_object"], result["authenticator_data"], result["signature"])
		}
		terminal := p.replaceKey == nil || secondReplacementStep || finishErr != nil
		if terminal {
			p.completed = true
			p.done <- finishErr
		}
		p.mu.Unlock()
		if finishErr != nil {
			log.Printf("amq-board: passkey verification failed: %v", finishErr)
			http.Error(w, "Passkey verification failed; see the terminal for details.", http.StatusForbidden)
			return
		}
		if replacementChallenge != nil {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"replace_challenge": base64.RawURLEncoding.EncodeToString(replacementChallenge),
				"allow_credential":  p.replaceKey.CredentialID,
			})
			return
		}
		_, _ = io.WriteString(w, "Passkey operation complete. You can close this page.")
	default:
		http.NotFound(w, r)
	}
}

func (p *passkeyPage) finishReplacement(result map[string]string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if p.pendingNew == nil {
		clientData, err1 := base64.RawURLEncoding.DecodeString(result["client_data_json"])
		attestation, err2 := base64.RawURLEncoding.DecodeString(result["attestation_object"])
		if err := errors.Join(err1, err2); err != nil {
			return nil, errors.New("the registration is not base64url")
		}
		key, err := passkey.VerifyRegistration(p.challenge, "localhost", p.origin, clientData, attestation)
		if err != nil {
			return nil, err
		}
		fingerprint, err := passkey.Fingerprint(key)
		if err != nil {
			return nil, err
		}
		binding := "amq-board passkey replace\x00" + base64.RawURLEncoding.EncodeToString(p.challenge) + "\x00" + fingerprint
		challenge := sha256.Sum256([]byte(binding))
		p.pendingNew = &passkey.Metadata{Key: key, RegisteredAt: p.now().UTC()}
		p.replacementChallenge = challenge[:]
		return challenge[:], nil
	}
	if _, err1 := base64.RawURLEncoding.DecodeString(result["client_data_json"]); err1 != nil {
		return nil, errors.New("the assertion is not base64url")
	}
	if _, err2 := base64.RawURLEncoding.DecodeString(result["authenticator_data"]); err2 != nil {
		return nil, errors.New("the assertion is not base64url")
	}
	if _, err3 := base64.RawURLEncoding.DecodeString(result["signature"]); err3 != nil {
		return nil, errors.New("the assertion is not base64url")
	}
	originOK := func(origin string) bool { return p.replaceKey.Origin != "" && origin == p.replaceKey.Origin }
	if err := passkey.VerifyAssertion(*p.replaceKey, p.replacementChallenge, originOK, result["authenticator_data"], result["client_data_json"], result["signature"]); err != nil {
		return nil, err
	}
	current, err := p.store.Load(ctx)
	if err != nil {
		return nil, err
	}
	if current.Key.SPKI != p.replaceKey.SPKI {
		return nil, errors.New("the registered passkey changed during replacement; no new key was saved")
	}
	if err := p.store.Save(ctx, *p.pendingNew); err != nil {
		return nil, err
	}
	p.saved = p.pendingNew
	return nil, nil
}

func (p *passkeyPage) finish(clientEncoded, attestationEncoded, assertionEncoded, signatureEncoded string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientData, err1 := base64.RawURLEncoding.DecodeString(clientEncoded)
	if p.key != nil {
		_, err2 := base64.RawURLEncoding.DecodeString(assertionEncoded)
		_, err3 := base64.RawURLEncoding.DecodeString(signatureEncoded)
		if err := errors.Join(err1, err2, err3); err != nil {
			return errors.New("the assertion is not base64url")
		}
		originOK := func(origin string) bool { return p.key.Origin != "" && origin == p.key.Origin }
		if err := passkey.VerifyAssertion(*p.key, p.challenge, originOK, assertionEncoded, clientEncoded, signatureEncoded); err != nil {
			return err
		}
		current, err := p.store.Load(ctx)
		if err != nil {
			return err
		}
		if current.Key.SPKI != p.key.SPKI {
			return errors.New("the registered passkey changed during removal; nothing was deleted")
		}
		return p.store.Delete(ctx)
	}
	attestation, err := base64.RawURLEncoding.DecodeString(attestationEncoded)
	if err := errors.Join(err1, err); err != nil {
		return errors.New("the registration is not base64url")
	}
	key, err := passkey.VerifyRegistration(p.challenge, "localhost", p.origin, clientData, attestation)
	if err != nil {
		return err
	}
	if _, err := p.store.Load(ctx); err == nil {
		return errors.New("a passkey was registered concurrently; this registration is refused")
	} else if !errors.Is(err, passkey.ErrNoKey) {
		return err
	}
	m := passkey.Metadata{Key: key, RegisteredAt: p.now().UTC()}
	if err := p.store.Create(ctx, m); err != nil {
		return err
	}
	p.saved = &m
	return nil
}

func (p *passkeyPage) html() string {
	challenge := base64.RawURLEncoding.EncodeToString(p.challenge)
	action, script := "Create the board passkey", ""
	if p.replaceKey != nil {
		action = "Replace the board passkey with a new authenticator"
	}
	if p.key == nil {
		user := base64.RawURLEncoding.EncodeToString(p.userID)
		script = fmt.Sprintf(`document.getElementById('b').onclick=async()=>{try{
const c=await navigator.credentials.create({publicKey:{challenge:d(%q),rp:{id:'localhost',name:'amq-board'},user:{id:d(%q),name:'amq-board owner',displayName:'amq-board owner'},
pubKeyCredParams:[{type:'public-key',alg:-7},{type:'public-key',alg:-8}],authenticatorSelection:{userVerification:'required',residentKey:'discouraged'},attestation:'none',timeout:120000}});
await send({client_data_json:e(c.response.clientDataJSON),attestation_object:e(c.response.attestationObject)});
}catch(x){st('Not created: '+x);}};`, challenge, user)
	} else {
		action = "Remove the board passkey with its current authenticator"
		script = fmt.Sprintf(`document.getElementById('b').onclick=async()=>{try{
const c=await navigator.credentials.get({publicKey:{challenge:d(%q),rpId:'localhost',userVerification:'required',timeout:120000,allowCredentials:[{type:'public-key',id:d(%q)}]}});
await send({authenticator_data:e(c.response.authenticatorData),client_data_json:e(c.response.clientDataJSON),signature:e(c.response.signature)});
}catch(x){st('Not removed: '+x);}};`, challenge, p.key.CredentialID)
	}
	body := `<h1>` + html.EscapeString(action) + `</h1><p>This CLI-issued page at ` + html.EscapeString(p.origin) + ` changes public passkey metadata.</p><button id="b">Confirm with authenticator</button><div id="s"></div>`
	return `<!doctype html><html><head><meta charset="utf-8"><title>amq-board passkey</title><style nonce="` + p.nonce + `">body{font:15px system-ui,sans-serif;max-width:46rem;margin:2rem auto;padding:0 1rem}button{font-size:1rem;padding:.5rem 1rem}#s{margin-top:1rem}</style></head><body>` + body + `<script nonce="` + p.nonce + `">
const d=s=>Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0));
const e=b=>btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');
const st=t=>document.getElementById('s').textContent=t;
async function send(res){const r=await fetch('done',{method:'POST',body:JSON.stringify(res)});
if(r.ok&&(r.headers.get('content-type')||'').startsWith('application/json')){const v=await r.json();
const c=await navigator.credentials.get({publicKey:{challenge:d(v.replace_challenge),rpId:'localhost',userVerification:'required',timeout:120000,allowCredentials:[{type:'public-key',id:d(v.allow_credential)}]}});
await send({authenticator_data:e(c.response.authenticatorData),client_data_json:e(c.response.clientDataJSON),signature:e(c.response.signature)});return;}
st(await r.text());}
` + script + `</script></body></html>`
}
