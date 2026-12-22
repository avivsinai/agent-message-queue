package route

import "testing"

func TestWalkerIgnoresTestCeilingEnvironment(t *testing.T) {
	stop := t.TempDir()
	t.Setenv("AMQ_TEST_WALK_CEILING", stop)
	if (Walker{}).StopsAt(stop) {
		t.Fatal("production walker obeyed the test-only environment")
	}
	if !(Walker{Stop: stop}).StopsAt(stop) {
		t.Fatal("explicit walk boundary was not applied")
	}
}
