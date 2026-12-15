//go:build darwin

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEvidenceRootOrderKeyCaseAliases(t *testing.T) {
	base := t.TempDir()
	lowerPath := filepath.Join(base, "a")
	upperPath := filepath.Join(base, "A")
	if err := runInit([]string{"--root", lowerPath, "--agents", "user"}); err != nil {
		t.Fatal(err)
	}
	lowerInfo, err := os.Stat(lowerPath)
	if err != nil {
		t.Fatal(err)
	}
	upperInfo, err := os.Stat(upperPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(lowerInfo, upperInfo) {
		t.Skip("temporary volume is case-sensitive")
	}
	lower := openDeliveryRootForCLITest(t, lowerPath)
	upper := openDeliveryRootForCLITest(t, upperPath)
	if lowerKey, upperKey := evidenceRootOrderKey(lower), evidenceRootOrderKey(upper); lowerKey != upperKey {
		t.Fatalf("case aliases have different order keys: %q != %q", lowerKey, upperKey)
	}
}
