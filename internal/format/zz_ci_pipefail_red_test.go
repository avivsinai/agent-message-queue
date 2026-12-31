package format

import "testing"

func TestCIPipefailDeliberateRed(t *testing.T) {
	t.Fatal("deliberate red: prove go test failure reaches the job through tee")
}
