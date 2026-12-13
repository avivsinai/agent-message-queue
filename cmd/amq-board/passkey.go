package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/board"
	"github.com/avivsinai/agent-message-queue/internal/exitcode"
	"github.com/avivsinai/agent-message-queue/internal/ownerproof"
	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

const passkeyPageAddress = "127.0.0.1:43777"

const passkeyUsage = `Usage: amq-board passkey register [--session <name>]
       amq-board passkey status [--json]
       amq-board passkey remove [--session <name>] [--lost]

Register or remove the Touch ID passkey for board Allow and one-way answers.
Registration and normal removal require the current authenticator. Lost-key
recovery requires --lost and typing LOST. Every write requires an owner terminal.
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
	code, err := runPasskeyWithEnv(ctx, args, stdin, stdout, passkey.KeychainStore(), newEnv(dir, execRunner{}))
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
		asJSON := flags.Bool("json", false, "print the sanitized status as JSON")
		if err := flags.Parse(args[1:]); err != nil || flags.NArg() != 0 {
			return exitUsage, errors.New("usage: amq-board passkey status [--json]")
		}
		status := passkey.ReadStatus(ctx, store)
		var err error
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
		amq, err := env.LookPath("amq")
		if err != nil {
			return exitGeneral, errors.New("installed amq unavailable")
		}
		if runner, ok := env.Run.(execRunner); ok {
			runner.amqExe = amq
			env.Run = runner
		}
		route, err := readBoardRoute(ctx, env, *session)
		if err != nil {
			return exitGeneral, err
		}
		if err := ownerproof.GuardWrite(route.BaseRoot, route.Me); err != nil {
			return 0, err
		}
		switch {
		case args[0] == "register":
			if _, err := store.Load(ctx); err == nil {
				return exitGeneral, errors.New("a passkey is already registered; remove it with the current authenticator first")
			} else if !errors.Is(err, passkey.ErrNoKey) {
				return exitGeneral, err
			}
			return 0, runPasskeyPage(ctx, store, nil, stdout)
		case *lost:
			if _, err := fmt.Fprint(stdout, "Type LOST to remove the board passkey: "); err != nil {
				return exitGeneral, err
			}
			line, err := io.ReadAll(io.LimitReader(stdin, 32))
			if err != nil {
				return exitGeneral, err
			}
			if strings.TrimSpace(string(line)) != "LOST" {
				return exitGeneral, errors.New("lost-key recovery was not confirmed")
			}
			m, err := store.Load(ctx)
			if err != nil {
				return exitGeneral, err
			}
			fingerprint, err := passkey.Fingerprint(m.Key)
			if err != nil {
				return exitGeneral, err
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

type passkeyPin struct {
	store       passkey.Store
	mu          sync.Mutex
	pinned      string
	logged      string
	initialized bool
	refused     bool
}

func (p *passkeyPin) status(ctx context.Context) passkey.Status {
	status := passkey.ReadStatus(ctx, p.store)
	p.mu.Lock()
	defer p.mu.Unlock()
	fingerprint := status.Fingerprint
	if !p.initialized {
		p.initialized = true
		p.pinned = fingerprint
	}
	if (status.State == "ready" || status.State == "unregistered") && fingerprint != p.logged {
		log.Printf("amq-board: passkey Keychain pin old=%s new=%s", p.logged, fingerprint)
		p.logged = fingerprint
	}
	if p.refused {
		return passkey.Status{State: "unavailable", Detail: "Passkey metadata changed; Allow and one-way answers are disabled until the board is restarted from an owner terminal."}
	}
	if status.State == "ready" || status.State == "unregistered" {
		if fingerprint != p.pinned {
			p.refused = true
			return passkey.Status{State: "unavailable", Detail: "Passkey metadata changed; Allow and one-way answers are disabled until the board is restarted from an owner terminal."}
		}
	}
	return status
}

type passkeyPage struct {
	store     passkey.Store
	key       *passkey.Key
	challenge []byte
	origin    string
	token     string
	nonce     string
	deadline  time.Time
	now       func() time.Time
	once      sync.Once
	done      chan error
}

func runPasskeyPage(ctx context.Context, store passkey.Store, key *passkey.Key, stdout io.Writer) error {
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
	ln, err := net.Listen("tcp", passkeyPageAddress)
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	p := &passkeyPage{store: store, key: key, challenge: challenge, origin: "http://localhost:43777",
		token: token, nonce: nonce, deadline: time.Now().Add(2 * time.Minute), now: time.Now, done: make(chan error, 1)}
	srv := &http.Server{Handler: p, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	defer func() { _ = srv.Shutdown(context.Background()) }()
	if _, err := fmt.Fprintf(stdout, "Open %s/%s/ to confirm with Touch ID.\n", p.origin, p.token); err != nil {
		return err
	}
	select {
	case err := <-p.done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Minute):
		return errors.New("the passkey challenge expired")
	}
}

func (p *passkeyPage) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != strings.TrimPrefix(p.origin, "http://") && r.Host != "127.0.0.1:"+strings.TrimPrefix(p.origin, "http://localhost:") {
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
		var result struct {
			ClientDataJSON    string `json:"client_data_json"`
			AttestationObject string `json:"attestation_object"`
			AuthenticatorData string `json:"authenticator_data"`
			Signature         string `json:"signature"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&result); err != nil {
			http.Error(w, "unreadable answer", http.StatusBadRequest)
			return
		}
		ran := false
		var finishErr error
		p.once.Do(func() {
			ran = true
			finishErr = p.finish(result.ClientDataJSON, result.AttestationObject, result.AuthenticatorData, result.Signature)
			p.done <- finishErr
		})
		if !ran {
			http.Error(w, "this challenge was already used", http.StatusConflict)
			return
		}
		if finishErr != nil {
			http.Error(w, finishErr.Error(), http.StatusForbidden)
			return
		}
		_, _ = io.WriteString(w, "Passkey operation complete. You can close this page.")
	default:
		http.NotFound(w, r)
	}
}

func (p *passkeyPage) finish(clientB64, attestationB64, authenticatorB64, signatureB64 string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientData, err1 := base64.RawURLEncoding.DecodeString(clientB64)
	if p.key != nil {
		_, err2 := base64.RawURLEncoding.DecodeString(authenticatorB64)
		_, err3 := base64.RawURLEncoding.DecodeString(signatureB64)
		if err := errors.Join(err1, err2, err3); err != nil {
			return errors.New("the assertion is not base64url")
		}
		originOK := func(origin string) bool { return p.key.Origin != "" && origin == p.key.Origin }
		if err := passkey.VerifyAssertion(*p.key, p.challenge, originOK, authenticatorB64, clientB64, signatureB64); err != nil {
			return err
		}
		return p.store.Delete(ctx)
	}
	attestation, err := base64.RawURLEncoding.DecodeString(attestationB64)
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
	return p.store.Save(ctx, passkey.Metadata{Key: key, RegisteredAt: p.now().UTC()})
}

func (p *passkeyPage) html() string {
	challenge := base64.RawURLEncoding.EncodeToString(p.challenge)
	action, script := "Create the board passkey", ""
	if p.key == nil {
		user := base64.RawURLEncoding.EncodeToString([]byte("amq-board owner"))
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
	body := `<h1>` + html.EscapeString(action) + `</h1><p>Only this CLI-issued page at ` + html.EscapeString(p.origin) + ` can change the Keychain record.</p><button id="b">Confirm with Touch ID</button><div id="s"></div>`
	return `<!doctype html><html><head><meta charset="utf-8"><title>amq-board passkey</title><style nonce="` + p.nonce + `">body{font:15px system-ui,sans-serif;max-width:46rem;margin:2rem auto;padding:0 1rem}button{font-size:1rem;padding:.5rem 1rem}#s{margin-top:1rem}</style></head><body>` + body + `<script nonce="` + p.nonce + `">
const d=s=>Uint8Array.from(atob(s.replace(/-/g,'+').replace(/_/g,'/')),c=>c.charCodeAt(0));
const e=b=>btoa(String.fromCharCode(...new Uint8Array(b))).replace(/\+/g,'-').replace(/\//g,'_').replace(/=+$/,'');
const st=t=>document.getElementById('s').textContent=t;
async function send(res){const r=await fetch('done',{method:'POST',body:JSON.stringify(res)});st(await r.text());}
` + script + `</script></body></html>`
}
