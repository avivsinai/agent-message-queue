package main

import (
	"fmt"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

// verifyParkedRootSeal compares the complete portable inventory. Host-local
// namespace and host evidence may change across a return; portable record
// identity may not.
func verifyParkedRootSeal(parked, sealed *zapstate.Manifest) error {
	if sealed == nil || len(parked.Entries) != len(sealed.Entries) {
		return fmt.Errorf("PARKED_DIVERGED: parked portable inventory differs from the previous seal")
	}
	for i := range parked.Entries {
		if !reflect.DeepEqual(parked.Entries[i], sealed.Entries[i]) {
			return fmt.Errorf("PARKED_DIVERGED: parked entry %s/%s differs from the previous seal", parked.Entries[i].Root, parked.Entries[i].Path)
		}
	}
	return nil
}
