package chatwatch

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/avivsinai/agent-message-queue/usage"
	"github.com/avivsinai/agent-message-queue/usage/edge"
)

func TestRecipientLookupUsesJSONArrayAndExactScope(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	route := testSpec(r).Route
	calls := 0
	client := AMQClient{Path: "amq", Run: func(_ context.Context, c edge.Command) edge.CommandReply {
		calls++
		if len(c.Args) > 0 && c.Args[0] == "who" {
			return edge.CommandReply{Stdout: []byte(`[{"name":"other","root":"` + route.BaseRoot + `/other","agents":[{"handle":"worker"}]},{"name":"","root":"` + route.Root + `","agents":[{"handle":"worker"}]}]`), ExitCode: usage.Some(0)}
		}
		data, _ := json.Marshal(environment{Root: route.Root, RootID: route.RootID, BaseRoot: route.BaseRoot, BaseRootID: route.BaseRootID})
		return edge.CommandReply{Stdout: data, ExitCode: usage.Some(0)}
	}}
	if err := client.ValidateRecipient(context.Background(), route, "worker"); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("recipient validation called %d commands", calls)
	}
}

func TestSendRejectsChangedIdentityAndInvalidReceipt(t *testing.T) {
	t.Parallel()
	r := testBase(t)
	route := testSpec(r).Route
	changedIdentity := true
	commands := 0
	client := AMQClient{Path: "amq", Run: func(_ context.Context, c edge.Command) edge.CommandReply {
		commands++
		pinnedRoot, pinnedBase := false, false
		for _, entry := range c.Env {
			pinnedRoot = pinnedRoot || entry == "AM_ROOT_ID="+route.RootID
			pinnedBase = pinnedBase || entry == "AM_BASE_ROOT_ID="+route.BaseRootID
		}
		if !pinnedRoot || !pinnedBase {
			t.Fatal("AMQ call omitted an authenticated identity pin")
		}
		if c.Args[0] == "send" {
			for _, arg := range c.Args {
				if strings.Contains(arg, "reply text") {
					t.Fatal("reply text entered AMQ argv")
				}
			}
			return edge.CommandReply{Stdout: []byte(`{"root":"` + route.Root + `","to":["worker"]}`), ExitCode: usage.Some(0)}
		}
		return edge.CommandReply{Stdout: amqEnvironment(t, route, changedIdentity), ExitCode: usage.Some(0)}
	}}
	_, err := client.Send(context.Background(), route, "worker", "Chat replies", "reply text")
	if err == nil || commands != 1 {
		t.Fatalf("identity replacement reached delivery: commands=%d, err=%v", commands, err)
	}
	changedIdentity = false
	commands = 0
	id, err := client.Send(context.Background(), route, "worker", "Chat replies", "reply text")
	if err == nil || id != "" || commands != 2 {
		t.Fatalf("send accepted a missing message ID: commands=%d, id=%q, err=%v", commands, id, err)
	}
}

func amqEnvironment(t *testing.T, route Route, changed bool) []byte {
	t.Helper()
	if changed {
		route.RootID = "replacement-id"
	}
	data, err := json.Marshal(environment{Root: route.Root, RootID: route.RootID, BaseRoot: route.BaseRoot, BaseRootID: route.BaseRootID})
	if err != nil {
		t.Fatal(err)
	}
	return data
}
