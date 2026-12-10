//go:build !darwin && !linux

package cli

import "testing"

func injectorFixtureHomeParent(realHome, _ string) string {
	return realHome
}

func requireInjectViaFixtureHome(t *testing.T) {
	t.Helper()
}

func TestInjectorFixtureHomeParentKeepsRealHome(t *testing.T) {
	home := `C:\Users\runneradmin`
	if got := injectorFixtureHomeParent(home, `D:\a\agent-message-queue`); got != home {
		t.Fatalf("home parent = %q, want unchanged home %q", got, home)
	}
}
