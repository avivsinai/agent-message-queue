package route

import "testing"

func TestTestWalkCeilingEntriesAreIndependent(t *testing.T) {
	firstReady := make(chan struct{})
	secondDone := make(chan struct{})
	t.Run("first", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		remove := AddTestWalkCeiling(dir)
		defer remove()
		close(firstReady)
		<-secondDone
		if !(Walker{}).StopsAt(dir) {
			t.Fatal("removing another fixture removed this fixture's ceiling")
		}
	})
	t.Run("second", func(t *testing.T) {
		t.Parallel()
		<-firstReady
		dir := t.TempDir()
		remove := AddTestWalkCeiling(dir)
		remove()
		close(secondDone)
		if (Walker{}).StopsAt(dir) {
			t.Fatal("removed fixture ceiling still matches")
		}
	})
}

func TestAddTestWalkCeilingCleanupDoesNotGrow(t *testing.T) {
	before := testWalkCeilingCount()
	for range 50 {
		remove := AddTestWalkCeiling(t.TempDir())
		remove()
	}
	if after := testWalkCeilingCount(); after != before {
		t.Fatalf("ceiling count = %d, want %d", after, before)
	}
}

func testWalkCeilingCount() int {
	walkCeilingsForTests.RLock()
	defer walkCeilingsForTests.RUnlock()
	return len(walkCeilingsForTests.paths)
}

func TestWalkerIgnoresTestCeilingEnvironment(t *testing.T) {
	stop := t.TempDir()
	t.Setenv("AMQ_TEST_WALK_CEILING", stop)
	if (Walker{}).StopsAt(stop) {
		t.Fatal("production walker obeyed the test-only environment")
	}
	SetTestWalkCeiling(stop)
	t.Cleanup(func() { SetTestWalkCeiling("") })
	if !(Walker{}).StopsAt(stop) {
		t.Fatal("explicit test ceiling was not applied")
	}
}
