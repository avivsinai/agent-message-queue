package format

import (
	"encoding/json"
	"strings"
	"testing"
)

// The queue policy adds write requirements without changing the released
// decision reader or the default writer.
func TestOwnerQuestionGuidanceIsOptInWriteValidation(t *testing.T) {
	const complete = `{"decision":{"options":[{"label":"Small","pros":["less code"],"cons":["less coverage"]},{"label":"Full","pros":["more coverage"],"cons":["more code"]}],"recommended":"Small","why":"it fixes the reported case","blocking":false}}`
	for _, tc := range []struct {
		name, raw, wantField string
	}{
		{name: "decision absent", raw: `{}`, wantField: "context.decision"},
		{name: "recommendation absent", raw: strings.Replace(strings.Replace(complete, `"recommended":"Small",`, "", 1), `,"why":"it fixes the reported case"`, "", 1), wantField: "context.decision.recommended"},
		{name: "why absent", raw: strings.Replace(complete, `,"why":"it fixes the reported case"`, "", 1), wantField: "context.decision.why"},
		{name: "pros absent", raw: strings.Replace(complete, `"pros":["less code"],`, "", 1), wantField: "context.decision.options[0].pros"},
		{name: "cons blank", raw: strings.Replace(complete, `"cons":["less coverage"]`, `"cons":[" "]`, 1), wantField: "context.decision.options[0].cons"},
		{name: "complete", raw: complete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var context map[string]any
			if err := json.Unmarshal([]byte(tc.raw), &context); err != nil {
				t.Fatal(err)
			}
			if _, _, err := ParseDecision(context); err != nil {
				t.Fatalf("released reader refused the decision: %v", err)
			}
			if err := ValidateDecisionForWrite(context); err != nil {
				t.Fatalf("default writer gained a requirement: %v", err)
			}
			err := ValidateOwnerQuestionGuidance(context)
			if tc.wantField == "" {
				if err != nil {
					t.Fatalf("complete question refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantField) {
				t.Fatalf("err = %v, want one naming %s", err, tc.wantField)
			}
		})
	}
}
