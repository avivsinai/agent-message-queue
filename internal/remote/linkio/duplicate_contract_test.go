package linkio

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
	"github.com/avivsinai/agent-message-queue/launchapi"
)

func duplicateContractError(err error) string {
	if err == nil {
		return ""
	}
	kind := fmt.Sprintf("%T", err)
	var refusal *protocol.Refusal
	if errors.As(err, &refusal) {
		kind = "*protocol.Refusal"
	}
	var strict *launchapi.StrictJSONError
	if errors.As(err, &strict) {
		kind = "*launchapi.StrictJSONError"
	}
	return kind + ": " + err.Error()
}

// The same bytes must keep each decoder's exact public contract when the
// duplicate-key token walkers share one core.
func TestDuplicateKeyContractsGolden(t *testing.T) {
	const (
		wrap     = "*fmt.wrapError: "
		refusal  = "*protocol.Refusal: "
		strict   = "*launchapi.StrictJSONError: "
		strError = "*errors.errorString: "
	)
	tests := []struct {
		name, raw string
		want      [4]string
	}{
		{"nested", `{"outer":{"Key":1,"Key":2}}`, [4]string{
			wrap + `parse context JSON: duplicate key "context.outer.Key"`,
			strError + `key "Key": body keys are [a-z0-9_]`,
			refusal + `invalid: key "Key": command keys are [a-z0-9_]`,
			strict + `decode launch intent v1: duplicate key "Key" at $.outer (code=duplicate_json_key)`,
		}},
		{"array", `[{"x":1,"x":2}]`, [4]string{
			wrap + `parse context JSON: want a JSON object`,
			strError + `duplicate key "x"`,
			refusal + `invalid: duplicate key "x"`,
			strict + `decode launch intent v1: duplicate key "x" at $[0] (code=duplicate_json_key)`,
		}},
		{"case", `{"OP":1,"op":2}`, [4]string{
			"",
			strError + `key "OP": body keys are [a-z0-9_]`,
			refusal + `invalid: key "OP": command keys are [a-z0-9_]`,
			wrap + `decode launch intent v1: json: unknown field "OP"`,
		}},
		{"second document", `{} {"x":1,"x":2}`, [4]string{
			wrap + `parse context JSON: invalid character '{' after top-level value`,
			strError + `duplicate key "x"`,
			refusal + `invalid: duplicate key "x"`,
			wrap + `decode launch intent v1: multiple JSON values`,
		}},
		{"large number", `1e1000`, [4]string{
			wrap + `parse context JSON: json: cannot unmarshal number 1e1000 into Go value of type float64`,
			"*json.UnmarshalTypeError: " + `json: cannot unmarshal number 1e1000 into Go value of type float64`,
			refusal + `invalid: malformed command: json: cannot unmarshal number 1e1000 into Go value of type float64`,
			wrap + `decode launch intent v1: json: cannot unmarshal number 1e1000 into Go value of type float64`,
		}},
		{"malformed", `{"a":1`, [4]string{
			wrap + `parse context JSON: unexpected end of JSON input`,
			strError + `unexpected EOF`,
			refusal + `invalid: malformed command: unexpected EOF`,
			wrap + `decode launch intent v1: unexpected end of JSON input`,
		}},
	}
	contracts := []struct {
		name string
		call func(string) error
	}{
		{"format", func(raw string) error { _, err := format.ParseContextStrict([]byte(raw)); return err }},
		{"link", func(raw string) error { var value any; return decodeStrict(json.RawMessage(raw), "", &value) }},
		{"protocol", func(raw string) error { _, err := protocol.DecodeCommand([]byte(raw)); return err }},
		{"launch", func(raw string) error { _, err := launchapi.DecodeLaunchIntentV1([]byte(raw)); return err }},
	}
	for _, test := range tests {
		for i, contract := range contracts {
			if got := duplicateContractError(contract.call(test.raw)); got != test.want[i] {
				t.Errorf("%s %s = %q, want %q", test.name, contract.name, got, test.want[i])
			}
		}
	}
}
