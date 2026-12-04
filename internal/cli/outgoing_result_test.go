package cli

import (
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
)

// printIndeterminateDelivery projects fsq's committed recipient state into a
// JSON result; callers can read it before a second send. (Indeterminate outcome report)
func TestPrintIndeterminateDelivery(t *testing.T) {
	committedErr := errors.New("sync new directory: stopped")
	for _, test := range []struct {
		name     string
		err      error
		delivery map[string]any
		noOutput bool
	}{
		{
			name: "first publish fails with no committed recipient",
			err: &fsq.PartialDeliveryError{
				Delivered: map[string]string{},
				Failed:    "a",
				Pending:   []string{"b"},
				Err:       errors.New("rename a: stopped"),
			},
			noOutput: true,
		},
		{
			name: "partial publication",
			err: &fsq.PartialDeliveryError{
				Delivered: map[string]string{"b": "/b/id.md", "a": "/a/id.md"},
				Failed:    "c",
				Pending:   []string{"e", "d"},
				Err:       errors.New("rename c: stopped"),
			},
			delivery: map[string]any{
				"delivered": []string{"a", "b"},
				"failed":    "c",
				"pending":   []string{"e", "d"},
				"error":     "rename c: stopped",
			},
		},
		{
			name: "committed recipient inside partial publication",
			err: &fsq.PartialDeliveryError{
				Delivered: map[string]string{"a": "/a/id.md", "b": "/b/id.md"},
				Pending:   []string{"c"},
				Err: &fsq.CommittedDurabilityError{
					Recipient: "b",
					Err:       committedErr,
				},
			},
			delivery: map[string]any{
				"delivered":     []string{"a", "b"},
				"pending":       []string{"c"},
				"indeterminate": "b",
				"error":         "delivery to b committed at , but durability is indeterminate: sync new directory: stopped; do not retry blindly",
			},
		},
		{
			name: "single peer committed delivery",
			err: reportDeliveryError("id", &fsq.CommittedDurabilityError{
				Recipient: "b",
				Err:       committedErr,
			}),
			delivery: map[string]any{
				"delivered":     []string{"b"},
				"pending":       []string{},
				"indeterminate": "b",
				"error":         "message id has a committed delivery; retrying may duplicate it: delivery to b committed at , but durability is indeterminate: sync new directory: stopped; do not retry blindly",
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := outgoingMessage{
				recipients:           []string{"a", "b", "c", "d", "e"},
				thread:               "jobs/partial",
				subject:              "subject",
				deliveryRoot:         "/root",
				displaySession:       "session",
				sourceSessionDisplay: "source-session",
				targetSession:        "target-session",
				jsonExtra:            map[string]any{"source_root": "/source-root"},
			}
			stdout, _, err := captureEnvOutput(t, func() error {
				return printIndeterminateDelivery(m, outgoingOutcome{ID: "id"}, test.err)
			})
			if err != nil {
				t.Fatal(err)
			}
			if test.noOutput {
				if stdout != "" {
					t.Fatalf("stdout = %q, want none without a committed recipient", stdout)
				}
				return
			}
			decoder := json.NewDecoder(strings.NewReader(stdout))
			var output map[string]any
			if err := decoder.Decode(&output); err != nil {
				t.Fatalf("result is not JSON: %v", err)
			}
			var trailing any
			if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
				t.Fatalf("more than one JSON result: %v", err)
			}
			for field, want := range map[string]any{
				"id":             "id",
				"thread":         "jobs/partial",
				"subject":        "subject",
				"root":           "/root",
				"session":        "session",
				"source_root":    "/source-root",
				"cross_session":  true,
				"source_session": "source-session",
				"target_session": "target-session",
			} {
				if !reflect.DeepEqual(output[field], want) {
					t.Errorf("%s = %#v, want %#v", field, output[field], want)
				}
			}
			if got := output["outbox"]; !reflect.DeepEqual(got, map[string]any{"written": false}) {
				t.Errorf("outbox = %#v", got)
			}
			encodedDelivery, err := json.Marshal(test.delivery)
			if err != nil {
				t.Fatal(err)
			}
			var want map[string]any
			if err := json.Unmarshal(encodedDelivery, &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(output["delivery"], want) {
				t.Errorf("delivery = %#v, want %#v", output["delivery"], want)
			}
		})
	}
}
