package desktopnotice

import "testing"

// The held-doorbell notice builds an AppleScript literal: a quote or
// backslash in the body must not end the string, and controls are removed.
func TestAppleScriptStringEscapesQuotesAndBackslashes(t *testing.T) {
	got := appleScriptString("say \"hi\" C:\\tmp\x07\nnext\u202eX")
	want := `"say \"hi\" C:\\tmp  next X"`
	if got != want {
		t.Fatalf("appleScriptString = %s, want %s", got, want)
	}
}
