package permlearn

import "testing"

func TestMaskBashWordsChecksSyntaxAfterSeparator(t *testing.T) {
	command := "mytool -- <<EOF\nSYNTHETIC\nEOF"
	if got := maskBashWords(command); got != "mytool -- ***" {
		t.Fatalf("maskBashWords() = %q, want one fail-closed mask", got)
	}
}

func TestMaskBashWordsRecognizesParsedSeparator(t *testing.T) {
	for _, separator := range []string{"'--'", `"--"`, `-\-`} {
		command := "mytool " + separator + " SYNTHETIC"
		want := "mytool " + separator + " ***"
		if got := maskBashWords(command); got != want {
			t.Errorf("maskBashWords(%q) = %q, want %q", command, got, want)
		}
	}
}
