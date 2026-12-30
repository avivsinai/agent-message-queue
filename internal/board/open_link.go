package board

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/passkey"
)

const openLinkScript = `const dec=s=>Uint8Array.from(atob(s.replaceAll("-","+").replaceAll("_","/")),c=>c.charCodeAt(0));
const enc=b=>btoa(String.fromCharCode(...new Uint8Array(b))).replaceAll("+","-").replaceAll("/","_").replaceAll("=","");
const post=async(p,x)=>{const r=await fetch(p,{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(x)});if(!r.ok)throw Error();return r.json()};
document.querySelector("#add").textContent="amq-board passkey add --address "+location.origin;
document.querySelector("button").onclick=async()=>{const b=document.querySelector("button");if(!window.PublicKeyCredential)return;b.disabled=true;const id=location.pathname.slice(6);try{const c=await post("/open-link/challenge",{id});const a=await navigator.credentials.get({publicKey:{challenge:dec(c.challenge),rpId:c.rp_id,allowCredentials:[],userVerification:"required",timeout:60000}});const r=a.response;const out=await post("/open-link/answer",{id,nonce:c.nonce,issued_at:c.issued_at,challenge:c.challenge,credential_id:a.id,client_data_json:enc(r.clientDataJSON),authenticator_data:enc(r.authenticatorData),signature:enc(r.signature)});if(!/^\/[A-Za-z0-9_-]+\/#[A-Za-z0-9/_-]*$/.test(out.target))throw Error();if(out.notice){document.querySelector("#error").textContent=out.notice;setTimeout(()=>location.replace(out.target),1500)}else location.replace(out.target)}catch(e){document.querySelector("#error").textContent="Sign-in did not work. Try again."}finally{b.disabled=false}};
if(!window.PublicKeyCredential)document.querySelector("#error").textContent="Open this link in Safari or Chrome.";`

const openLinkPage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="referrer" content="no-referrer"><title>AMQ Board sign in</title></head><body><main><h1>Sign in to AMQ Board</h1><button type="button">Sign in</button><p id="error" role="alert"></p><p>If this phone has no passkey for this address, add one with <code id="add"></code>.</p><p>If an older passkey cannot sign in, remove it with <code>amq-board passkey remove &lt;name&gt;</code>, then add it again.</p></main><script>` + openLinkScript + `</script></body></html>`

type openLinkWire struct {
	ID            string `json:"id"`
	Nonce         string `json:"nonce"`
	IssuedAt      string `json:"issued_at"`
	Challenge     string `json:"challenge"`
	CredentialID  string `json:"credential_id"`
	ClientData    string `json:"client_data_json"`
	Authenticator string `json:"authenticator_data"`
	Signature     string `json:"signature"`
}

func openLinkPagePath(path string) bool {
	id, found := strings.CutPrefix(path, "/open/")
	return found && validOpenLinkID(id)
}

func validOpenLinkID(id string) bool {
	if len(id) > 128 {
		return false
	}
	for index := range len(id) {
		char := id[index]
		letterOrDigit := char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9'
		if !letterOrDigit && (index == 0 || !strings.ContainsRune("._-", rune(char))) {
			return false
		}
	}
	return true
}

func (l *Live) handleOpenLink(w http.ResponseWriter, r *http.Request, token string) bool {
	switch r.URL.EscapedPath() {
	case "/open-link/challenge":
		l.handleOpenChallenge(w, r)
	case "/open-link/answer":
		l.handleOpenAnswer(w, r, token)
	default:
		if !openLinkPagePath(r.URL.EscapedPath()) {
			return false
		}
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return true
		}
		sum := sha256.Sum256([]byte(openLinkScript))
		w.Header().Set("Content-Security-Policy", fmt.Sprintf("default-src 'none'; script-src 'sha256-%s'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'", base64.StdEncoding.EncodeToString(sum[:])))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(openLinkPage))
	}
	return true
}

func (l *Live) openLinkAuthorized(w http.ResponseWriter, r *http.Request, path string) bool {
	if r.Method != http.MethodPost || r.URL.EscapedPath() != path || r.URL.RawQuery != "" || r.URL.ForceQuery || !l.proxied(r.Host) || len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != l.ProxyOrigin {
		writeSignoffError(w, http.StatusForbidden, "open-link authority invalid")
		return false
	}
	return true
}

func decodeOpenLink(w http.ResponseWriter, r *http.Request, wire *openLinkWire) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, answerRequestMaxBytes))
	decoder.DisallowUnknownFields()
	return decoder.Decode(wire) == nil && decoder.Decode(&struct{}{}) == io.EOF
}

func openLinkChallenge(key, nonce []byte, issuedAt time.Time, origin, rootID, requestID string) []byte {
	hash := hmac.New(sha256.New, key)
	_, _ = hash.Write([]byte("amq-board/open-link-v1\x00"))
	for _, field := range [][]byte{nonce, []byte(issuedAt.Format(time.RFC3339Nano)), []byte(origin), []byte(rootID), []byte(requestID)} {
		_ = binary.Write(hash, binary.BigEndian, uint32(len(field)))
		_, _ = hash.Write(field)
	}
	return hash.Sum(nil)
}

func (l *Live) handleOpenChallenge(w http.ResponseWriter, r *http.Request) {
	if !l.openLinkAuthorized(w, r, "/open-link/challenge") {
		return
	}
	var wire openLinkWire
	if !decodeOpenLink(w, r, &wire) || !validOpenLinkID(wire.ID) || len(l.OpenLinkKey) == 0 {
		writeSignoffError(w, http.StatusBadRequest, "invalid open-link challenge")
		return
	}
	nonce := make([]byte, 32)
	if _, err := rand.Read(nonce); err != nil {
		writeSignoffError(w, http.StatusInternalServerError, "could not create a challenge")
		return
	}
	now := l.Now().UTC()
	challenge := openLinkChallenge(l.OpenLinkKey, nonce, now, l.ProxyOrigin, l.RootID, wire.ID)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"nonce": base64.RawURLEncoding.EncodeToString(nonce), "issued_at": now.Format(time.RFC3339Nano), "challenge": base64.RawURLEncoding.EncodeToString(challenge), "rp_id": signoffHost(l.ProxyOrigin), "credential_ids": []string{}})
}

func (l *Live) handleOpenAnswer(w http.ResponseWriter, r *http.Request, token string) {
	if !l.openLinkAuthorized(w, r, "/open-link/answer") {
		return
	}
	failed := true
	var keyReadErr error
	defer func() {
		if failed {
			l.noteOpenLinkFailure(keyReadErr)
		}
	}()
	var wire openLinkWire
	if !decodeOpenLink(w, r, &wire) || !validOpenLinkID(wire.ID) || len(l.OpenLinkKey) == 0 {
		writeSignoffError(w, http.StatusBadRequest, "invalid open-link answer")
		return
	}
	issued, timeErr := time.Parse(time.RFC3339Nano, wire.IssuedAt)
	nonce, nonceErr := base64.RawURLEncoding.DecodeString(wire.Nonce)
	challenge, challengeErr := base64.RawURLEncoding.DecodeString(wire.Challenge)
	expected := openLinkChallenge(l.OpenLinkKey, nonce, issued, l.ProxyOrigin, l.RootID, wire.ID)
	if timeErr != nil || nonceErr != nil || challengeErr != nil || len(nonce) != 32 || len(challenge) != 32 || wire.Nonce != base64.RawURLEncoding.EncodeToString(nonce) || subtle.ConstantTimeCompare(challenge, expected) != 1 {
		writeSignoffError(w, http.StatusForbidden, "open-link challenge invalid or expired")
		return
	}
	l.openLinkMu.Lock()
	now := l.Now()
	if now.Before(issued) || !now.Before(issued.Add(signoffLifetime)) {
		l.openLinkMu.Unlock()
		writeSignoffError(w, http.StatusForbidden, "open-link challenge invalid or expired")
		return
	}
	for used, expires := range l.openLinkUsed {
		if !now.Before(expires) {
			delete(l.openLinkUsed, used)
		}
	}
	if _, used := l.openLinkUsed[string(nonce)]; used {
		l.openLinkMu.Unlock()
		writeSignoffError(w, http.StatusForbidden, "open-link challenge already used")
		return
	}
	key, keyRefusal, keyReadErr := l.signoffKey(l.ProxyOrigin, wire.CredentialID, false)
	refused := keyRefusal != "" || passkey.VerifyAssertion(key.Key(), challenge, func(origin string) bool { return origin == l.ProxyOrigin }, wire.Authenticator, wire.ClientData, wire.Signature) != nil
	if !refused {
		if l.openLinkUsed == nil {
			l.openLinkUsed = map[string]time.Time{}
		}
		l.openLinkUsed[string(nonce)] = issued.Add(signoffLifetime)
	}
	l.openLinkMu.Unlock()
	if refused {
		writeSignoffError(w, http.StatusForbidden, "open-link sign-in refused")
		return
	}
	failed = false
	target, notice := "inbox", ""
	if wire.ID != "" {
		var raw []byte
		var err error
		if l.OwnerOpen != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			raw, err = l.OwnerOpen(ctx)
			cancel()
		}
		if err != nil && l.Logf != nil {
			l.Logf("open-link owner list: %v", err)
		}
		l.mu.Lock()
		model := l.model
		l.mu.Unlock()
		target, notice = openLinkTarget(raw, model, wire.ID)
	}
	w.Header().Set("Content-Type", "application/json")
	reply := map[string]string{"target": "/" + token + "/#" + target}
	if notice != "" {
		reply["notice"] = notice
	}
	_ = json.NewEncoder(w).Encode(reply)
}

func openLinkTarget(raw []byte, model Model, id string) (target, notice string) {
	var list struct {
		Coverage struct {
			Complete bool `json:"complete"`
		} `json:"coverage"`
		Requests []struct {
			ID string `json:"id"`
		} `json:"requests"`
	}
	valid := json.Unmarshal(raw, &list) == nil
	if !valid {
		return "inbox", "The board could not read every request."
	}
	target, notice = "inbox/answered", "No open request has this link. It may be answered already."
	for _, request := range list.Requests {
		if request.ID == id {
			target, notice = "inbox", ""
			items := model.Inbox.Items
			if model.Inbox.Older != nil {
				items = append(slices.Clone(items), model.Inbox.Older.Owner...)
			}
			matches, anchor := 0, ""
			for _, item := range items {
				key := item.messageKey
				if key == "" {
					key = item.ID
				}
				if strings.HasSuffix(key, "#"+id) {
					matches++
					anchor = inboxAnchor(item.ID)
				}
			}
			switch matches {
			case 1:
				target = anchor
			case 0:
				notice = "This request reaches the board within about a minute."
			}
			break
		}
	}
	if !list.Coverage.Complete {
		if notice != "" {
			notice += " "
		}
		notice += "The board could not read every request."
	}
	return target, notice
}

// SHORTCUT: a quiet burst's final count waits for the next failure; a timer would flush it.
func (l *Live) noteOpenLinkFailure(keyReadErr error) {
	l.openLinkMu.Lock()
	defer l.openLinkMu.Unlock()
	l.openLinkFailures++
	if keyReadErr != nil {
		l.openLinkKeyFailures++
		l.openLinkLastError = keyReadErr.Error()
	}
	if l.Now().Sub(l.openLinkFailureLog) < time.Minute {
		return
	}
	if l.Logf != nil {
		if l.openLinkKeyFailures > 0 {
			l.Logf("open-link sign-in failures: %d (key file unreadable: %d, last error: %s)", l.openLinkFailures, l.openLinkKeyFailures, l.openLinkLastError)
		} else {
			l.Logf("open-link sign-in failures: %d", l.openLinkFailures)
		}
	}
	l.openLinkFailures, l.openLinkKeyFailures, l.openLinkLastError, l.openLinkFailureLog = 0, 0, "", l.Now()
}
