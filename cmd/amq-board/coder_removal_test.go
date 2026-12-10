package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestCoderRemovalMessagePlan(t *testing.T) {
	plan := coderRemovalMessagePlan("/base", "alpha", "worker-1", "captain", "A-12345678-abcdefabcdef")
	if plan.root != "/base/alpha" || plan.session != "alpha" || plan.thread != "p2p/captain__user" || plan.recipient != "captain" {
		t.Fatalf("routing = %+v", plan)
	}
	wantBody := "Remove worker-1 from team alpha.\n\n" +
		"Requested by the owner through AMQ.\n" +
		"The board has not removed the coder or changed the team record.\n" +
		"Stop this coder's seat and confirm here; the team record updates on the next real team event.\n" +
		"Reply with what you did or why you did not do it.\n\n" +
		"AMQ-Coder-Remove-ID: A-12345678-abcdefabcdef\n"
	if plan.body != wantBody {
		t.Fatalf("body:\n%s\nwant:\n%s", plan.body, wantBody)
	}
	wantContext := `{"coder_removal":{"action_id":"A-12345678-abcdefabcdef","session":"alpha","handle":"worker-1","lead":"captain"}}`
	var context map[string]map[string]string
	if err := json.Unmarshal([]byte(plan.argv[len(plan.argv)-1]), &context); err != nil {
		t.Fatal(err)
	}
	if len(context) != 1 || len(context["coder_removal"]) != 4 || plan.argv[len(plan.argv)-1] != wantContext {
		t.Fatalf("context = %s", plan.argv[len(plan.argv)-1])
	}
	wantArgv := []string{"amq", "send", "--me", "user", "--to", "captain", "--kind", "question",
		"--subject", "Remove worker-1 from alpha", "--body", "-", "--json", "--thread", "p2p/captain__user", "--context", wantContext}
	if !slices.Equal(plan.argv, wantArgv) || !allowlistedOwnerArgv(plan.argv) {
		t.Fatalf("argv = %q", plan.argv)
	}
}

func TestCoderRemovalMessageUsesBaseSessionLabel(t *testing.T) {
	plan := coderRemovalMessagePlan("/base", "", "worker-1", "captain", "A-12345678-abcdefabcdef")
	if plan.root != "/base" || plan.session != "" || plan.argv[9] != "Remove worker-1 from base root" {
		t.Fatalf("base plan = %+v", plan)
	}
}
