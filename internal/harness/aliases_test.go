package harness

import (
	"strings"
	"testing"
)

func TestAliasConfigurationRefusesInvalidDeclarations(t *testing.T) {
	for _, tc := range []struct{ document, reason string }{
		{`{"aliases":{"work-agent":"pi","work-agent":"claude"}}`, "duplicate alias"},
		{`{"aliases":{"WORK-Agent.exe":"pi","work-agent":"pi"}}`, "duplicate alias"},
		{`{"aliases":{},"aliases":{}}`, "duplicate key"},
		{`{"aliases":{"PI.exe":"claude"}}`, "reserved"},
		{`{"aliases":{"cursor":"pi"}}`, "reserved"},
		{`{"aliases":{"amq-acp":"pi"}}`, "reserved"},
		{`{"aliases":{"/bin/work-agent":"pi"}}`, "invalid alias basename"},
		{`{"aliases":{"work-agent":"next","next":"pi"}}`, "known harness"},
		{`{"aliases":{"work-agent":"other"}}`, "known harness"},
		{`{"aliases":[]}`, "expected an object"},
		{`{"alias":{}}`, "unknown key"},
		{`{}` + `{}`, "invalid JSON"},
	} {
		if _, err := ParseAliases([]byte(tc.document)); err == nil || !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%s: got %v, want refusal containing %q", tc.document, err, tc.reason)
		}
	}
}
