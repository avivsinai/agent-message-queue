package source

import (
	"encoding/json"
	"testing"
)

// Followed requests use context.follow.target and the reducer's
// replacement-resolved Target, not the record kind or a request_id field.
func TestParseThreadOpenProjectsOwnerFollow(t *testing.T) {
	data := []byte(`{
		"schema":"amq/thread-open/v1",
		"follow_read":true,
		"follows":[{
			"record":{
				"id":"follow-1","from":"builder","to":["user"],"thread":"follow/follow-1",
				"subject":"Tell me when done","body":"Follow request request-1","kind":"status",
				"created":"2027-01-02T10:00:00Z","context":{"follow":{"for":"user","target":"request-1"}}
			},
			"session":"s1","target":"request-2","state":"result",
			"request":{"id":"request-2","from":"owner","to":["builder"],"subject":"Deploy the fix","body":"Deploy build 42 and verify it"},
			"result":{
				"id":"answer-1","from":"user","to":["builder"],"thread":"work/deploy",
				"body":"Deployed and verified","kind":"answer","created":"2027-01-02T10:05:00Z"
			}
		},{
			"record":{
				"id":"follow-missing","from":"user","to":["user"],"thread":"follow/follow-missing",
				"subject":"Tell me when done","kind":"status","created":"2027-01-02T09:00:00Z"
			},
			"target":"request-gone","state":"cannot_tell","reason":"request evidence is missing",
			"request_subject":"Publish the artifacts","request_body":"Publish the signed artifacts","request_agent":"deployer"
		},{
			"record":{"id":"follow-ended","from":"builder","created":"2027-01-02T10:00:00Z","thread":"follow/follow-ended"},
			"state":"ended"
		}]
	}`)
	facts, err := parseThreadOpen(data)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.FollowRead || len(facts.Follows) != 2 {
		t.Fatalf("follow facts = %+v", facts)
	}
	follow := facts.Follows[0]
	if follow.ID != "follow-1" || follow.Kind != "request" || follow.Session != "s1" || follow.Agent != "builder" ||
		follow.Subject != "Deploy the fix" || follow.RequestBody != "Deploy build 42 and verify it" ||
		follow.Target != "request-2" || follow.State != "result" || follow.ResultID != "answer-1" ||
		follow.ResultBody != "Deployed and verified" || follow.Since.IsZero() || follow.ResultAt.IsZero() {
		t.Fatalf("projected follow = %+v", follow)
	}
	missing := facts.Follows[1]
	if missing.Subject != "Publish the artifacts" || missing.RequestBody != "Publish the signed artifacts" ||
		missing.Agent != "deployer" || missing.State != "cannot_tell" {
		t.Fatalf("missing-evidence snapshot = %+v", missing)
	}
}

func TestParseThreadOpenOrdersOwnerFollows(t *testing.T) {
	record := func(id, created string) map[string]any {
		return map[string]any{"id": id, "created": created, "context": map[string]any{"follow": map[string]any{"subject": id}}}
	}
	follow := func(id, created, state, resultAt string) map[string]any {
		row := map[string]any{"record": record(id, created), "state": state}
		if resultAt != "" {
			row["result"] = record("result-"+id, resultAt)
		}
		return row
	}
	data, err := json.Marshal(map[string]any{"schema": "amq/thread-open/v1", "follows": []any{
		follow("following-new", "2027-01-02T09:00:00Z", "following", ""),
		follow("cannot-old", "2027-01-02T07:00:00Z", "cannot_tell", ""),
		follow("done-old", "2027-01-02T06:00:00Z", "result", "2027-01-02T10:00:00Z"),
		follow("following-old", "2027-01-02T08:00:00Z", "following", ""),
		follow("done-new", "2027-01-02T05:00:00Z", "result", "2027-01-02T11:00:00Z"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	facts, err := parseThreadOpen(data)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"done-new", "done-old", "cannot-old", "following-old", "following-new"}
	for i, id := range want {
		if facts.Follows[i].ID != id {
			t.Fatalf("follow order = %+v, want %v", facts.Follows, want)
		}
	}
}
