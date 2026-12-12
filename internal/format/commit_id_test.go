package format

import (
	"errors"
	"strings"
	"testing"
)

func TestParseCommitID(t *testing.T) {
	full40 := "8f973544d99cf25e89772df1935cd1b23b6b23bf"
	full64 := "8f973544d99cf25e89772df1935cd1b23b6b23bf8f973544d99cf25e89772df1"

	id, err := ParseCommitID(full40)
	if err != nil || id.String() != full40 {
		t.Fatalf("full 40: id=%q err=%v", id.String(), err)
	}
	// Uppercase hex normalizes to lowercase.
	up, err := ParseCommitID("8F973544D99CF25E89772DF1935CD1B23B6B23BF")
	if err != nil || !up.Equal(id) {
		t.Fatalf("uppercase normalize: id=%q err=%v", up.String(), err)
	}
	// A 64-hex id with the same 40-char prefix is a different id.
	id64, err := ParseCommitID(full64)
	if err != nil {
		t.Fatalf("full 64: %v", err)
	}
	if id.Equal(id64) {
		t.Fatal("40-hex head must not equal a 64-hex id with the same prefix")
	}
	// Short tokens and non-hex are refused with the typed sentinel, and the
	// raw malformed value is not echoed.
	for _, bad := range []string{"", "8f97354", "8f973544d99cf25e89772df1935cd1b23b6b23b", "zz73544d99cf25e89772df1935cd1b23b6b23bf"} {
		_, err := ParseCommitID(bad)
		if !errors.Is(err, ErrInvalidCommitID) {
			t.Fatalf("ParseCommitID(%q) error = %v, want ErrInvalidCommitID", bad, err)
		}
		if bad != "" && strings.Contains(err.Error(), bad) {
			t.Fatalf("ParseCommitID(%q) echoed the raw value: %v", bad, err)
		}
	}
	// Zero never equals zero.
	var zero CommitID
	if zero.Equal(zero) || zero.Equal(id) || id.Equal(zero) {
		t.Fatal("zero CommitID must not equal any CommitID")
	}
	if !zero.IsZero() || id.IsZero() {
		t.Fatal("IsZero mismatch")
	}
	// CommitIDsEqual is exact, case-insensitive on input, and refuses non-full.
	if !CommitIDsEqual(full40, "8F973544D99CF25E89772DF1935CD1B23B6B23BF") {
		t.Fatal("CommitIDsEqual must match full ids case-insensitively")
	}
	if CommitIDsEqual(full40, full64) {
		t.Fatal("CommitIDsEqual must not match a 40-hex head to a 64-hex id")
	}
	if CommitIDsEqual(full40[:12], full40) || CommitIDsEqual(full40, "") {
		t.Fatal("CommitIDsEqual must refuse short or empty tokens")
	}
}
