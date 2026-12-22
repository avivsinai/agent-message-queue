package route

import "testing"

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
