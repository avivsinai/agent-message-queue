package source

import "testing"

// Followed requests use context.follow.target and the reducer's
// replacement-resolved Target, not the record kind or a request_id field.
func TestParseThreadOpenProjectsOwnerFollow(t *testing.T) {
	data := []byte(`{
		"schema":"amq/thread-open/v1",
		"follow_read":true,
		"follows":[{
			"record":{
				"id":"follow-1","from":"builder","to":["user"],"thread":"follow/follow-1",
				"subject":"Follow deploy","body":"Follow request request-1","kind":"status",
				"created":"2027-01-02T10:00:00Z","context":{"follow":{"for":"user","target":"request-1"}}
			},
			"session":"s1","target":"request-2","state":"result",
			"result":{
				"id":"answer-1","from":"user","to":["builder"],"thread":"work/deploy",
				"body":"Deployed and verified","kind":"answer","created":"2027-01-02T10:05:00Z"
			}
		},{
			"record":{"id":"follow-ended","from":"builder","created":"2027-01-02T10:00:00Z","thread":"follow/follow-ended"},
			"state":"ended"
		}]
	}`)
	facts, err := parseThreadOpen(data)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.FollowRead || len(facts.Follows) != 1 {
		t.Fatalf("follow facts = %+v", facts)
	}
	follow := facts.Follows[0]
	if follow.ID != "follow-1" || follow.Kind != "request" || follow.Session != "s1" ||
		follow.Target != "request-2" || follow.State != "result" || follow.ResultID != "answer-1" ||
		follow.ResultBody != "Deployed and verified" || follow.Since.IsZero() || follow.ResultAt.IsZero() {
		t.Fatalf("projected follow = %+v", follow)
	}
}
