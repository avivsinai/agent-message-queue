//go:build linux

package adoption

import "testing"

func TestEffectiveCapabilities(t *testing.T) {
	capabilities, err := effectiveCapabilities([]byte("Name:\tamq\nCapEff:\t0000000000280000\n"))
	if err != nil || capabilities != 0x280000 {
		t.Fatalf("capabilities=%x err=%v", capabilities, err)
	}
}

func TestProcMountinfoRejectsRestrictedSuperblockOptions(t *testing.T) {
	data := []byte("417 415 0:75 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw,hidepid=2\n")
	if err := validateProcMountinfo(data); err == nil {
		t.Fatal("restricted procfs superblock options accepted")
	}
}

func TestProcMountinfoAcceptsEffectiveUnrestrictedProcfs(t *testing.T) {
	data := []byte("417 415 0:75 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw,hidepid=0\n")
	if err := validateProcMountinfo(data); err != nil {
		t.Fatalf("unrestricted procfs refused: %v", err)
	}
}
