package board

import (
	"fmt"
	"testing"
)

func TestTeamCreateSchemaTwoReadsConsultantOnEveryHarness(t *testing.T) {
	for _, harness := range []string{"claude", "codex", "pi", "agy"} {
		t.Run(harness, func(t *testing.T) {
			raw := fmt.Sprintf(`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"consultant","harness":%q,"model":"consultant-model"}],"launcher":"tmux"}`, harness)
			request, err := DecodeTeamCreatePayload(raw)
			if err != nil || len(request.Seats) != 2 || request.Seats[1].Type != "consultant" || request.Seats[1].Harness != harness {
				t.Fatalf("consultant request = %+v, %v", request, err)
			}
		})
	}
}

func TestTeamCreateSchemaTwoConsultantRowsRemainDistinct(t *testing.T) {
	raw := `{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":"consultant","harness":"pi","model":"same-model"},{"type":"consultant","harness":"pi","model":"same-model"}],"launcher":"tmux"}`
	request, err := DecodeTeamCreatePayload(raw)
	if err != nil || len(request.Seats) != 3 {
		t.Fatalf("duplicate consultant configurations must remain valid: %+v, %v", request, err)
	}
	for _, invalidType := range []string{"reviewer", "researcher", "builder"} {
		raw := fmt.Sprintf(`{"schema_version":2,"name":"demo","repository":"example","mission":"Read.","seats":[{"type":"lead","harness":"claude","model":"lead-model"},{"type":%q,"harness":"pi","model":"model"}],"launcher":"tmux"}`, invalidType)
		if _, err := DecodeTeamCreatePayload(raw); err == nil {
			t.Fatalf("unapproved follower type %q was accepted", invalidType)
		}
	}
}
