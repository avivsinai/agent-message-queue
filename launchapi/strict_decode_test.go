package launchapi

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestStrictJSONDuplicateKeyReturnsTypedCode(t *testing.T) {
	for _, test := range []struct {
		name, input, wantKey string
	}{
		{name: "exact", input: `{"outer":{"Key":1,"Key":2}}`, wantKey: "Key"},
		{name: "case variant", input: `{"outer":{"Key":1,"key":2}}`, wantKey: "key"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var decoded map[string]int
			err := decodeStrictJSON([]byte(test.input), &decoded)
			var strictErr *StrictJSONError
			if !errors.As(err, &strictErr) || strictErr.Code != StrictJSONDuplicateKey {
				t.Fatalf("duplicate error = %v, typed=%#v; want code %q", err, strictErr, StrictJSONDuplicateKey)
			}
			if strictErr.Path != "$.outer" || strictErr.Key != test.wantKey {
				t.Fatalf("duplicate location = %#v; want $.outer/%s", strictErr, test.wantKey)
			}
		})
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
