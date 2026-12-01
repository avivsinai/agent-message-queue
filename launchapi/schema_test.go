package launchapi

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	internallaunch "github.com/avivsinai/agent-message-queue/internal/launch"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"
)

func TestPublishedSchemaCompiles(t *testing.T) {
	t.Helper()
	rawSchema, err := os.ReadFile("../schemas/launch-api-v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemaDocument any
	if err := json.Unmarshal(rawSchema, &schemaDocument); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("launch-api-v1.schema.json", schemaDocument); err != nil {
		t.Fatal(err)
	}
	for _, definition := range []string{"PrepareResultV1", "ApplyResultV1"} {
		if _, err := compiler.Compile("launch-api-v1.schema.json#/$defs/" + definition); err != nil {
			t.Fatalf("compile %s: %v", definition, err)
		}
	}
}

func validateApplyResultSchema(t *testing.T, result ApplyResultV1) {
	t.Helper()
	rawSchema, err := os.ReadFile("../schemas/launch-api-v1.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemaDocument any
	if err := json.Unmarshal(rawSchema, &schemaDocument); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("launch-api-v1.schema.json", schemaDocument); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile("launch-api-v1.schema.json#/$defs/ApplyResultV1")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var instance any
	if err := json.Unmarshal(encoded, &instance); err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(instance); err != nil {
		t.Fatalf("ApplyResultV1 does not satisfy the published schema: %v\nJSON: %s", err, encoded)
	}
}

// Round-seven case A: the public post-mutation refusal uses valid prepared
// identity and JSON arrays even when the internal observation inputs are nil.
func TestApplyCommittedActionRequiredResultSchema(t *testing.T) {
	digest := func(c string) string { return "sha256:" + strings.Repeat(c, 64) }
	result := fromInternalApplyResult(internallaunch.ApplyResult{
		Outcome: "action_required", ReasonCode: "launch_action_required",
		SubjectSchema: internallaunch.SubjectSchemaV2, SubjectDigest: digest("a"),
		PlanDigest: digest("b"), TrustDigest: digest("c"), Backend: "original", Disposition: "committed",
	})
	if result.Roster.Desired == nil || result.Roster.Present == nil || result.Roster.Missing == nil || result.Roster.Extra == nil || result.Observations == nil {
		t.Fatalf("public JSON would emit null collections: %#v", result)
	}
	validateApplyResultSchema(t, result)
}
