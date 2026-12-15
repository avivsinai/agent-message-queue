package launchapi

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStrictJSONDuplicateKeyReturnsTypedCode(t *testing.T) {
	var decoded map[string]int
	err := decodeStrictJSON([]byte(`{"outer":{"Key":1,"Key":2}}`), &decoded)
	var strictErr *StrictJSONError
	if !errors.As(err, &strictErr) || strictErr.Code != StrictJSONDuplicateKey {
		t.Fatalf("duplicate error = %v, typed=%#v; want code %q", err, strictErr, StrictJSONDuplicateKey)
	}
	if strictErr.Path != "$.outer" || strictErr.Key != "Key" {
		t.Fatalf("duplicate location = %#v; want $.outer/Key", strictErr)
	}
}

func TestStrictJSONAllowsCaseDistinctKeys(t *testing.T) {
	var decoded map[string]map[string]int
	if err := decodeStrictJSON([]byte(`{"outer":{"Key":1,"key":2}}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded["outer"]) != 2 || decoded["outer"]["Key"] != 1 || decoded["outer"]["key"] != 2 {
		t.Fatalf("case-distinct keys were not preserved: %#v", decoded)
	}
}

// Regression for issue #595: an unbounded-depth document OOM-killed the
// process. The structural scan must fail closed with a typed code at the
// first depth over the limit.
// Regression: F2 review; a large key and array must not build quadratic paths.
func TestStrictJSONLargeKeyArrayStaysLinear(t *testing.T) {
	data := []byte(`{"` + strings.Repeat("k", 1<<20) + `":[` + strings.TrimSuffix(strings.Repeat("0,", 524288), ",") + `]}`)
	started := time.Now()
	var decoded any
	if err := decodeStrictJSON(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Fatalf("large key and array took %s", elapsed)
	}
}

func TestStrictJSONRejectsDepthOverLimitWithTypedCode(t *testing.T) {
	raw := []byte(strings.Repeat("[", StrictJSONMaxDepth+1) + "null" + strings.Repeat("]", StrictJSONMaxDepth+1))
	var decoded any
	err := decodeStrictJSON(raw, &decoded)
	var strictErr *StrictJSONError
	if !errors.As(err, &strictErr) || strictErr.Code != StrictJSONDepthExceeded {
		t.Fatalf("depth %d error = %v, typed=%#v; want code %q", StrictJSONMaxDepth+1, err, strictErr, StrictJSONDepthExceeded)
	}
	var decodedOK any
	if err := decodeStrictJSON([]byte(strings.Repeat("[", StrictJSONMaxDepth)+"null"+strings.Repeat("]", StrictJSONMaxDepth)), &decodedOK); err != nil {
		t.Fatalf("depth %d at the limit rejected: %v", StrictJSONMaxDepth, err)
	}
}
