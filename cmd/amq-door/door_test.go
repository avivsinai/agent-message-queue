package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// inProcess answers the requests of an MCP client without a network.
type inProcess struct {
	handler http.Handler
	token   string
}

func (p inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+p.token)
	if r.Body == nil {
		r.Body = http.NoBody
	}
	w := httptest.NewRecorder()
	p.handler.ServeHTTP(w, r)
	return w.Result(), nil
}

// TestHostedAgentReadsAndAnswersOnce covers the main path of a hosted agent:
// it reads one question, answers it, repeats the call, and loses its access
// when the operator removes the login.
func TestHostedAgentReadsAndAnswersOnce(t *testing.T) {
	st := &state{dir: t.TempDir()}
	for _, dir := range []string{"seats", "locks", "results"} {
		if err := os.Mkdir(filepath.Join(st.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config{Origin: "https://door.example.com", Root: "/queue", RequestsPerMinute: 100}
	token := newSecret("writer")
	if err := st.writeSeat(seat{Name: "writer", Root: cfg.Root, Resource: cfg.resource(), Active: true, Token: hashSecret(token)}); err != nil {
		t.Fatal(err)
	}

	waiting := true
	var replies []string
	run := func(_ context.Context, stdin string, _ int, args ...string) (output, error) {
		out := "[]"
		switch args[0] {
		case "list":
			if waiting {
				out = `[{"id":"m1","from":"alice","subject":"Plan","created":"2026-01-02T03:04:05Z","kind":"question","body":"Ready?\n"}]`
			}
		case "reply":
			replies = append(replies, strings.Join(args, " ")+" < "+stdin)
			out = `{"id":"r1","in_reply_to":"m1"}`
		case "read":
			waiting = false
			out = `{"header":{"id":"m1"},"body":"Ready?\n"}`
		}
		return output{stdout: []byte(out)}, nil
	}
	d := &door{state: st, log: log.New(io.Discard, "", 0)}
	d.config.Store(cfg)
	d.amq = &amqCLI{config: d.config.Load, run: run}

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: cfg.resource(), DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: inProcess{d.handler([]byte("key")), token}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any, out any) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("%s: %v %+v", tool, err, result)
		}
		data, _ := json.Marshal(result.StructuredContent)
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatal(err)
		}
	}

	var mail readOutput
	call("read", map[string]any{}, &mail)
	want := []message{{ID: "m1", From: "alice", Kind: "question", Subject: "Plan", Time: "2026-01-02T03:04:05Z", Text: "Ready?\n"}}
	if !slices.Equal(mail.Messages, want) {
		t.Fatalf("read = %+v, want %+v", mail.Messages, want)
	}
	for range 2 {
		var sent delivery
		call("reply", map[string]any{"id": "m1", "text": "Yes"}, &sent)
		if sent != (delivery{Status: "delivered", MessageID: "r1"}) {
			t.Fatalf("reply = %+v", sent)
		}
	}
	if want := []string{"reply --root /queue --me writer --id m1 --notify wake --body - --json < Yes"}; !slices.Equal(replies, want) {
		t.Fatalf("amq replies = %q, want %q", replies, want)
	}
	if waiting {
		t.Fatal("the answered message still waits")
	}

	if err := st.revoke(t.Context(), "writer"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "read"}); err == nil {
		t.Fatal("read worked after the login was removed")
	}
}
