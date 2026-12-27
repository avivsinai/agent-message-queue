package main

import (
	"context"
	"encoding/json"
	"errors"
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

func testState(t *testing.T) *state {
	t.Helper()
	st := &state{dir: t.TempDir()}
	for _, dir := range []string{"seats", "locks", "results"} {
		if err := os.Mkdir(filepath.Join(st.dir, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return st
}

// TestHostedAgentReadsAndAnswersOnce covers the main path of a hosted agent:
// it reads one question, answers it, repeats the call, and loses its access
// when the operator removes the login.
func TestHostedAgentReadsAndAnswersOnce(t *testing.T) {
	st := testState(t)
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

// Review finding: each invented name in a token request left one lock file.
func TestUnknownMailboxLeavesNoLockFile(t *testing.T) {
	st := testState(t)
	err := st.updateSeat(t.Context(), "nobody", &config{}, func(*seat) error { return nil })
	if !errors.Is(err, errRevoked) {
		t.Fatalf("error = %v, want %v", err, errRevoked)
	}
	if left, err := os.ReadDir(filepath.Join(st.dir, "locks")); err != nil || len(left) != 0 {
		t.Fatalf("lock files = %v, %v", left, err)
	}
}

// Review finding: after a failed add, a second add gave a login for a mailbox
// that another program had made in between.
func TestAddAfterFailedAddRefusesMailboxOfAnother(t *testing.T) {
	st, cfg := testState(t), &config{Origin: "https://door.example.com", Root: "/queue"}
	who, initCode := `[]`, 1
	amq := &amqCLI{config: func() *config { return cfg }, run: func(_ context.Context, _ string, _ int, args ...string) (output, error) {
		if args[0] == "init" {
			return output{code: initCode}, nil
		}
		return output{stdout: []byte(who)}, nil
	}}
	if _, err := st.add(t.Context(), cfg, amq, "bob", "", true); err == nil {
		t.Fatal("add worked although amq init failed")
	}
	who, initCode = `[{"scope":"base","agents":[{"handle":"bob"}]}]`, 0
	if shown, err := st.add(t.Context(), cfg, amq, "bob", "", true); err == nil {
		t.Fatalf("add took the mailbox of another: %q", shown)
	}
}

type badRedirect struct{}

func (badRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"http://%zz" + r.URL.Path}}, Body: http.NoBody, Request: r}, nil
}

// Review finding: a receiver could put the webhook address in the log.
func TestWebhookFailureHidesTheAddress(t *testing.T) {
	err := callWebhook(t.Context(), &http.Client{Transport: badRedirect{}}, "https://hook.example.com/private-path")
	if err == nil || strings.Contains(err.Error(), "private-path") {
		t.Fatalf("error = %v, want a failure without the address", err)
	}
}

// Review findings: a name that no roster has was reported as delivered, and
// two certain refusals were reported as uncertain.
func TestSendSaysWhenNothingWasSent(t *testing.T) {
	for _, tc := range []struct {
		to   string
		code int
		want string
	}{
		{"nobody", 1, "Use who"},
		{"typo", 1, "Use who"},
		{"alice", 1, "not certain"},
		{"alice", 5, "nothing was sent"},
		{"alice", 6, "nothing was sent"},
	} {
		amq := &amqCLI{config: func() *config { return &config{Root: "/queue"} }, run: func(_ context.Context, _ string, _ int, args ...string) (output, error) {
			if args[0] == "who" {
				return output{stdout: []byte(`[{"scope":"base","agents":[{"handle":"alice","registration_status":"declared"},{"handle":"typo","registration_status":"unregistered"}]}]`)}, nil
			}
			if tc.code == 1 && !slices.Contains(args, "--strict") {
				return output{stdout: []byte(`{"id":"s1"}`)}, nil
			}
			return output{code: tc.code}, nil
		}}
		_, err := amq.send(t.Context(), "writer", sendInput{To: tc.to, Kind: "status", Notify: "wake", Text: "x"})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("send to %s with exit %d = %v, want %q", tc.to, tc.code, err, tc.want)
		}
	}
}

// Review finding: a page without its damaged message looked like an empty
// mailbox. The note that amq writes for an empty mailbox is no damage.
func TestReadReportsADamagedMessage(t *testing.T) {
	stderr := "note: 1 pending for \"writer\" in sibling session \"s1\"\n"
	d := &door{amq: &amqCLI{config: func() *config { return &config{} }, run: func(context.Context, string, int, ...string) (output, error) {
		return output{stdout: []byte("[]"), stderr: stderr}, nil
	}}}
	if _, err := d.read(t.Context(), login{name: "writer"}, readInput{}); err != nil {
		t.Fatalf("read of an empty mailbox = %v", err)
	}
	stderr = "warning: skipping corrupt message m1.md: missing frontmatter start\n"
	if out, err := d.read(t.Context(), login{name: "writer"}, readInput{}); err == nil {
		t.Fatalf("read = %+v, want a refusal", out)
	}
}
