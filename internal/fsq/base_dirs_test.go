package fsq

import "testing"

func TestBaseOwnsDirNameIncludesThreads(t *testing.T) {
	// agent-message-queue-r1oj: session children share the base with the
	// queue's threads directory.
	if !BaseOwnsDirName("threads") {
		t.Fatal("BaseOwnsDirName(threads) = false, want true")
	}
}
