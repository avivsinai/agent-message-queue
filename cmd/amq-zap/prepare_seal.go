package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path/filepath"
	"reflect"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
	"github.com/avivsinai/agent-message-queue/internal/zaptx"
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

// verifySealedArtifacts authenticates retained source bytes before any parked
// comparison. It returns the prior root manifest used for inventory comparison.
func verifySealedArtifacts(c *fsq.DeliveryRoot, seal *zaptx.SourceSeal) (*zapstate.Manifest, error) {
	if seal == nil || len(seal.Artifacts) == 0 || seal.Artifacts[0].Name != "root" {
		return nil, fmt.Errorf("PARKED_DIVERGED: previous source seal has no root artifact")
	}
	var parked *zapstate.Manifest
	for _, artifact := range seal.Artifacts {
		f, info, err := c.OpenRegularNoFollow(filepath.Join("seal-"+seal.Tx, artifact.Name))
		if err != nil {
			return nil, fmt.Errorf("PARKED_DIVERGED: retained artifact %s is unavailable: %v", artifact.Name, err)
		}
		if !fsq.SingleLink(info) || info.Mode().Perm() != 0600 {
			_ = f.Close()
			return nil, fmt.Errorf("PARKED_DIVERGED: retained artifact %s is not private regular evidence", artifact.Name)
		}
		h := sha256.New()
		n, copyErr := io.Copy(h, f)
		closeErr := f.Close()
		sum := hex.EncodeToString(h.Sum(nil))
		if copyErr != nil || closeErr != nil || n != artifact.Size || sum != artifact.SHA256 {
			return nil, fmt.Errorf("PARKED_DIVERGED: retained artifact %s differs from its sealed descriptor", artifact.Name)
		}
		if artifact.Name == "root" {
			f, _, err := c.OpenRegularNoFollow(filepath.Join("seal-"+seal.Tx, artifact.Name))
			if err != nil {
				return nil, err
			}
			parked, _, err = zapstate.Read(f, nil, archiveClassify)
			_ = f.Close()
			if err != nil {
				return nil, fmt.Errorf("PARKED_DIVERGED: retained root archive is unreadable: %v", err)
			}
		}
	}
	return parked, nil
}
