package fsq

import (
	"encoding/json"
	"testing"
)

func TestFileVersionFieldsRoundTripEveryIdentityField(t *testing.T) {
	original := FileVersion{exists: true, dev: 7, ino: 11, mode: 0o600, size: 123, mtime: 456, ctime: 789}
	got, ok := FileVersionFromFields(original.Fields())
	if !ok || got != original {
		t.Fatalf("round trip = %#v, %v, want %#v", got, ok, original)
	}
	var incomplete FileVersionFields
	if err := json.Unmarshal([]byte(`{"exists":true,"device":7,"inode":11,"mode":384,"size":123,"mtime_ns":456}`), &incomplete); err != nil {
		t.Fatal(err)
	}
	if _, ok := FileVersionFromFields(incomplete); ok {
		t.Fatal("missing ctime was accepted as a complete file identity")
	}
}
