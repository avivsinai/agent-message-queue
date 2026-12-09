package chatwatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/usagetransport/command"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

const (
	maxReaderBytes = 1 << 20
	readDeadline   = 30 * time.Second
)

// Message is the only provider data AMQ accepts. It is never command input
// except through a caller-provided reader executable and fixed arguments.
type Message struct {
	Timestamp string `json:"ts"`
	Sender    string `json:"sender"`
	Text      string `json:"text"`
	ThreadTS  string `json:"thread_ts,omitempty"`
	Subtype   string `json:"subtype,omitempty"`
}

type ReadError struct {
	Kind       string
	RetryAfter time.Duration
	Err        error
}

func (e *ReadError) Error() string {
	if e.Err == nil {
		return e.Kind
	}
	return e.Kind + ": " + e.Err.Error()
}

func (e *ReadError) Unwrap() error { return e.Err }

// Reader executes the configured response reader. Its credential provider
// stays outside AMQ. It is read-only: AMQ supplies no mutations or auth data.
type Reader struct {
	Command []string
	Timeout time.Duration
	Run     edge.Runner
}

func (r Reader) Read(ctx context.Context, conversation, threadTS, since string) ([]Message, error) {
	if !convPattern.MatchString(conversation) || !validTS(since) || (threadTS != "" && !validTS(threadTS)) {
		return nil, &ReadError{Kind: "invalid_request", Err: errors.New("invalid conversation or timestamp")}
	}
	if len(r.Command) == 0 || r.Command[0] == "" {
		return nil, &ReadError{Kind: "reader_not_configured", Err: errors.New("reader command is required")}
	}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = readDeadline
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	args := append([]string{}, r.Command[1:]...)
	args = append(args, "read", conversation, "--since", since)
	if threadTS != "" {
		args = append(args, "--thread", threadTS)
	}
	args = append(args, "--json")
	run := r.Run
	if run == nil {
		run = command.Run
	}
	reply := run(ctx, edge.Command{Path: r.Command[0], Args: args, Env: []string{"AMQ_CHATWATCH=1"}, MaxOut: maxReaderBytes})
	code, ok := reply.ExitCode.Get()
	if ok && code == 6 {
		return nil, &ReadError{Kind: "sign_in_required"}
	}
	if ok && code == 7 {
		var status struct {
			RetryAfter json.Number `json:"retry_after"`
		}
		_ = json.Unmarshal(reply.Stdout, &status)
		return nil, &ReadError{Kind: "busy", RetryAfter: retryAfterDuration(status.RetryAfter.String())}
	}
	if reply.Err != nil {
		if ctx.Err() != nil {
			return nil, &ReadError{Kind: "read_timeout", Err: reply.Err}
		}
		if errors.Is(reply.Err, exec.ErrNotFound) {
			return nil, &ReadError{Kind: "reader_not_installed", Err: reply.Err}
		}
		return nil, &ReadError{Kind: "reader_failed", Err: reply.Err}
	}
	if !ok {
		return nil, &ReadError{Kind: "invalid_response", Err: errors.New("missing reader exit status")}
	}
	if code != 0 {
		return nil, &ReadError{Kind: "reader_failed", Err: fmt.Errorf("reader exited %d", code)}
	}
	var response struct {
		Messages []Message `json:"msgs"`
	}
	dec := json.NewDecoder(bytes.NewReader(reply.Stdout))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&response); err != nil {
		return nil, &ReadError{Kind: "invalid_response", Err: err}
	}
	if response.Messages == nil {
		return nil, &ReadError{Kind: "invalid_response", Err: errors.New("msgs must be an array")}
	}
	if err := requireJSONEnd(dec); err != nil {
		return nil, &ReadError{Kind: "invalid_response", Err: err}
	}
	return response.Messages, nil
}

// Parse a JSON number as a delay, not as a Slack timestamp. A duration has
// nanosecond precision; values outside its range are capped by our own bound.
func retryAfterDuration(raw string) time.Duration {
	const maxDuration = time.Duration(1<<63 - 1)
	seconds, err := strconv.ParseFloat(raw, 64)
	if seconds <= 0 || math.IsNaN(seconds) || err != nil && !errors.Is(err, strconv.ErrRange) {
		return 0
	}
	delay := seconds * float64(time.Second)
	if delay >= float64(maxDuration) {
		return maxDuration
	}
	return time.Duration(delay)
}

func requireJSONEnd(dec *json.Decoder) error {
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("unexpected trailing JSON value")
		}
		return err
	}
	return nil
}
