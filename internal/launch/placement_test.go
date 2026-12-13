package launch

import (
	"reflect"
	"testing"
)

func TestResolvePlacementOmittedUsesLegacy(t *testing.T) {
	for _, backend := range []string{LauncherTMux, LauncherCMux, LauncherGhostty, LauncherRex, CommandsBackendName} {
		preview, err := ResolvePlacement(backend, nil)
		if err != nil || !preview.Supported || preview.Requested != nil {
			t.Fatalf("%s omitted preview = %#v, %v", backend, preview, err)
		}
		if !reflect.DeepEqual(preview.Effective, legacyPlacement(backend)) {
			t.Fatalf("%s effective = %+v, want %+v", backend, preview.Effective, legacyPlacement(backend))
		}
	}
}
