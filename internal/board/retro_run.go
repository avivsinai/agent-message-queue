package board

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"mime"
	"net/http"
)

type retroRunResult struct {
	Attempted bool   `json:"attempted"`
	Reason    string `json:"reason,omitempty"`
}

func (l *Live) retroRunRefusal() (string, bool) {
	if l.RetroRun == nil {
		return "Retro Run now is unavailable", true
	}
	if l.AnswerNotice != "" {
		return l.AnswerNotice, true
	}
	if l.OwnerWriteRefusal != nil {
		return l.OwnerWriteRefusal()
	}
	return "", false
}

func (l *Live) retroRunEnabled() bool {
	_, refused := l.retroRunRefusal()
	return !refused
}

func (l *Live) handleRetroRun(w http.ResponseWriter, r *http.Request, host string) {
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	w.Header().Set("Content-Type", "application/json")
	write := func(status int, result retroRunResult) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(result)
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		write(http.StatusMethodNotAllowed, retroRunResult{Reason: "use POST"})
		return
	}
	if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "http://"+host ||
		len(r.Header.Values("X-AMQ-Write-Token")) != 1 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-AMQ-Write-Token")), []byte(l.WriteToken)) != 1 {
		write(http.StatusForbidden, retroRunResult{Reason: "page authority expired or invalid"})
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		write(http.StatusUnsupportedMediaType, retroRunResult{Reason: "expected JSON"})
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil {
		write(http.StatusBadRequest, retroRunResult{Reason: "request could not be read"})
		return
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil || body == nil || len(body) != 0 {
		write(http.StatusBadRequest, retroRunResult{Reason: "expected an empty JSON object"})
		return
	}
	if !l.retroRunEnabled() {
		write(http.StatusForbidden, retroRunResult{Reason: "Retro Run now is disabled for this board"})
		return
	}
	attempted, err := l.RetroRun(r.Context())
	if err != nil {
		if l.Logf != nil {
			l.Logf("%s", PublicCommandDetail("Retro run failed", err))
		}
		write(http.StatusInternalServerError, retroRunResult{Attempted: attempted, Reason: PublicCommandDetail("Retro run failed", err)})
		return
	}
	if !attempted {
		write(http.StatusConflict, retroRunResult{Reason: "a retro run is in progress"})
		return
	}
	write(http.StatusOK, retroRunResult{Attempted: true, Reason: "Retro run complete."})
}
