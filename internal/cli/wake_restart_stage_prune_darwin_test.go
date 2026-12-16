//go:build darwin

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDarwinWakeStagePruneReclaimsOnlyOldUnopenedStagesAcrossRoots(t *testing.T) {
	setDarwinWakeRestartStateHomeForTest(t, t.TempDir())
	oldRecord := newDarwinWakeRestartStageRecordForRootTest(t, canonicalWakeRoot(t.TempDir()), "old-seat")
	writeDarwinWakeStageForTest(t, oldRecord.StagePath, "old")
	oldDarwinWakeStageForTest(t, oldRecord.StagePath)
	legacyRecord := newDarwinWakeRestartStageRecordForRootTest(t, canonicalWakeRoot(t.TempDir()), "legacy-seat")
	legacyRoot, err := darwinWakeRestartLegacyStageRoot()
	if err != nil {
		t.Fatal(err)
	}
	legacyRecord.StagePath, err = planWakeRestartStageUnderRootPlatform(legacyRecord, legacyRoot)
	if err != nil {
		t.Fatal(err)
	}
	writeDarwinWakeStageForTest(t, legacyRecord.StagePath, "legacy")
	oldDarwinWakeStageForTest(t, legacyRecord.StagePath)
	liveRecord := newDarwinWakeRestartStageRecordForRootTest(t, canonicalWakeRoot(t.TempDir()), "live-seat")
	writeDarwinWakeStageForTest(t, liveRecord.StagePath, "live")
	oldDarwinWakeStageForTest(t, liveRecord.StagePath)
	freshRecord := newDarwinWakeRestartStageRecordForTest(t)
	writeDarwinWakeStageForTest(t, freshRecord.StagePath, "fresh")
	saved := wakeRestartStageProcessPaths
	t.Cleanup(func() { wakeRestartStageProcessPaths = saved })
	wakeRestartStageProcessPaths = func(names map[string]bool) (map[string]bool, error) {
		if !names["amq"] {
			t.Fatalf("prune did not inspect the staged executable name: %v", names)
		}
		return map[string]bool{liveRecord.StagePath: true}, nil
	}
	pruneDarwinWakeRestartStages()
	for _, path := range []string{oldRecord.StagePath, legacyRecord.StagePath} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("old stage %s remains: %v", path, err)
		}
	}
	for _, path := range []string{liveRecord.StagePath, freshRecord.StagePath} {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("preserved stage %s: %v", path, err)
		}
	}
}

func TestDarwinWakeRestartBindsWhenStageProcessInspectionFails(t *testing.T) {
	setDarwinWakeRestartStateHomeForTest(t, t.TempDir())
	record := newDarwinWakeRestartStageRecordForTest(t)
	writeDarwinWakeStageForTest(t, record.StagePath, "old")
	oldDarwinWakeStageForTest(t, record.StagePath)
	plannedRecord := newDarwinWakeRestartStageRecordForRootTest(t, record.Root, "planned")
	plannedRecord.Candidate = record.Candidate
	saved := wakeRestartStageProcessPaths
	t.Cleanup(func() { wakeRestartStageProcessPaths = saved })
	wakeRestartStageProcessPaths = func(map[string]bool) (map[string]bool, error) {
		return nil, errors.New("inspection unavailable")
	}
	bound, err := bindWakeRestartCandidateForRecordPlatform(plannedRecord)
	if err != nil {
		t.Fatalf("process inspection stopped wake restart: %v", err)
	}
	if _, err := os.Stat(record.StagePath); err != nil {
		t.Fatalf("old stage was deleted after failed inspection: %v", err)
	}
	if _, err := os.Stat(bound.executionPath); err != nil {
		t.Fatalf("new stage was not published: %v", err)
	}
	if err := bound.close(); err != nil {
		t.Fatal(err)
	}
}

func writeDarwinWakeStageForTest(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
}

func oldDarwinWakeStageForTest(t *testing.T, path string) {
	t.Helper()
	old := time.Now().Add(-wakeRestartStageRetention - time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}
