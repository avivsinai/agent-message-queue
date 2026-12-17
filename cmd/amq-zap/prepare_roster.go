package main

import (
	"fmt"
	"os"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/zapstate"
)

// verifyRosterLineage validates the parked and incoming rosters. The source
// roster replaces the parked roster during its tenure; creation evidence
// identifies the family and must not change.
func verifyRosterLineage(b *fsq.DeliveryRoot, rootArtifact string, parked, incoming *zapstate.Manifest) error {
	var localCreated, remoteCreated string
	for _, entry := range parked.Entries {
		if entryTarget(entry) != "meta/config.json" {
			continue
		}
		data, err := readRecord(b, entryTarget(entry))
		if err != nil {
			return err
		}
		cfg, err := zapstate.Roster(data)
		if err != nil {
			return fmt.Errorf("PARKED_DIVERGED: invalid parked roster: %v", err)
		}
		localCreated = cfg.CreatedUTC
	}
	if err := readIncomingRoster(rootArtifact, incoming, func(created string) { remoteCreated = created }); err != nil {
		return err
	}
	if localCreated != "" && remoteCreated != "" && localCreated != remoteCreated {
		return fmt.Errorf("PARKED_DIVERGED: parked and incoming rosters belong to different families")
	}
	return nil
}

func readIncomingRoster(rootArtifact string, incoming *zapstate.Manifest, found func(string)) error {
	wanted := false
	for _, entry := range incoming.Entries {
		if entryTarget(entry) == "meta/config.json" {
			wanted = true
		}
	}
	if !wanted {
		return nil
	}
	f, err := os.Open(rootArtifact)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, _, err = zapstate.Read(f, func(entry zapstate.Entry, data []byte) error {
		if entryTarget(entry) != "meta/config.json" {
			return nil
		}
		cfg, err := zapstate.Roster(data)
		if err != nil {
			return err
		}
		found(cfg.CreatedUTC)
		return nil
	}, archiveClassify)
	return err
}
