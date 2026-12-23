package pi

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/ownedfile"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

// InspectClosedResidue proves that a stopped Pi bridge has no open delivery.
// Doorbell, urgent-steering and activity records are host-local evidence; the
// mail they concern remains in the mailbox. The caller separately checks live
// queue writers before moving the root.
func InspectClosedResidue(root, handle string) error {
	dir := bridgePath(root, handle, piWire)
	entries, err := readRetainedDirectory(dir, true)
	if err != nil || entries == nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			switch entry.Name() {
			case "requests", "receipts", "events", "cancels", "doorbell", "urgent-steer", "activity", "gate-dialogs":
			default:
				return fmt.Errorf("unexpected pi bridge directory %s", entry.Name())
			}
			continue
		}
		name := entry.Name()
		if name != "bridge.liveness" {
			if pid, ok := strings.CutPrefix(name, "granted-guard."); !ok || !strings.HasSuffix(pid, ".json") || strings.TrimSuffix(pid, ".json") == "" {
				return fmt.Errorf("unexpected pi bridge file %s", name)
			}
		}
		if err := checkRetainedRegular(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	live, err := readRetainedLiveness(filepath.Join(dir, "bridge.liveness"))
	if err != nil {
		return err
	}
	if live != nil && live.Live {
		state, why := launch.InspectHolder(launch.HolderIdentity{PID: live.PID, ProcessStart: live.ProcessStart})
		if state != launch.LeaseStale {
			return fmt.Errorf("pi bridge process is not proven stopped: %s", why)
		}
	}
	for _, sub := range []string{"requests", "receipts", "events", "cancels", "doorbell", "activity"} {
		names, err := readRetainedDirectory(filepath.Join(dir, sub), false)
		if err != nil {
			return err
		}
		for _, entry := range names {
			name := entry.Name()
			switch sub {
			case "requests":
				ref, ok := strings.CutSuffix(name, ".json")
				if !ok {
					return errors.New("unexpected request file " + name)
				}
				if err := inspectRetainedRequest(dir, ref); err != nil {
					return fmt.Errorf("requests/%s: %w", name, err)
				}
			case "receipts", "events", "cancels":
				if !validExchangeFilename(sub, name) {
					return fmt.Errorf("unexpected %s file %s", sub, name)
				}
			case "doorbell":
				if !validDoorbellFilename(name) {
					return fmt.Errorf("unexpected doorbell file %s", name)
				}
			case "activity":
				session, ok := strings.CutSuffix(name, ".jsonl")
				if !ok || !harness.ValidPiSessionID(session) {
					return fmt.Errorf("invalid activity filename %s", name)
				}
			}
			if err := checkRetainedRegular(filepath.Join(dir, sub, name)); err != nil {
				return err
			}
		}
	}
	for _, sub := range []string{"urgent-steer", "gate-dialogs"} {
		if err := inspectRetainedNestedRecords(filepath.Join(dir, sub), sub == "urgent-steer"); err != nil {
			return err
		}
	}
	return nil
}

func readRetainedDirectory(dir string, allowDirectories bool) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && !allowDirectories || entry.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unexpected entry %s/%s", dir, entry.Name())
		}
	}
	return entries, nil
}

func checkRetainedRegular(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !fsq.SingleLink(info) {
		return fmt.Errorf("pi bridge record %s is not a single-link regular file", path)
	}
	return nil
}

func inspectRetainedNestedRecords(dir string, generations bool) error {
	entries, err := readRetainedDirectory(dir, generations)
	if err != nil || entries == nil {
		return err
	}
	if !generations {
		return inspectRetainedNestedFiles(dir, "", entries)
	}
	for _, generation := range entries {
		if !generation.IsDir() || !validGeneration(generation.Name()) {
			return fmt.Errorf("unexpected entry %s/%s", dir, generation.Name())
		}
		names, err := readRetainedDirectory(filepath.Join(dir, generation.Name()), false)
		if err != nil {
			return err
		}
		if err := inspectRetainedNestedFiles(filepath.Join(dir, generation.Name()), generation.Name(), names); err != nil {
			return err
		}
	}
	return nil
}

func inspectRetainedNestedFiles(dir, generation string, entries []os.DirEntry) error {
	for _, entry := range entries {
		name := entry.Name()
		id, ok := strings.CutSuffix(name, ".json")
		if !ok {
			return fmt.Errorf("unexpected file %s/%s", dir, name)
		}
		if generation == "" {
			if len(id) != 36 || strings.Count(id, "-") != 4 || strings.Trim(id, "0123456789abcdef-") != "" {
				return fmt.Errorf("unexpected gate-dialog file %s/%s", dir, name)
			}
		} else {
			if suffix, hasSuffix := strings.CutSuffix(id, ".result"); hasSuffix {
				id = suffix
			} else if suffix, hasSuffix := strings.CutSuffix(id, ".observed"); hasSuffix {
				id = suffix
			}
			if len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" {
				return fmt.Errorf("unexpected file %s/%s", dir, name)
			}
		}
		if err := checkRetainedRegular(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func validExchangeFilename(sub, name string) bool {
	var ref string
	var ok bool
	if sub == "events" {
		ref, ok = strings.CutSuffix(name, ".jsonl")
	} else {
		ref, ok = strings.CutSuffix(name, ".json")
	}
	if !ok {
		return false
	}
	_, _, _, err := protocol.DecodeRef(ref)
	return err == nil
}

func validDoorbellFilename(name string) bool {
	attempt := ""
	for _, suffix := range []string{".decision.json", ".result.json", ".turn.json", ".cohort.json", ".json"} {
		if strings.HasSuffix(name, suffix) {
			attempt = strings.TrimSuffix(name, suffix)
			break
		}
	}
	if len(attempt) < 9 || len(attempt) > 64 || !strings.HasPrefix(attempt, "doorbell-") {
		return false
	}
	for _, char := range attempt {
		if char != '-' && (char < 'a' || char > 'z') && (char < '0' || char > '9') {
			return false
		}
	}
	return true
}

func readRetainedJSON(path string, target any) error {
	data, exists, err := ownedfile.ReadSetting(filepath.Dir(path), filepath.Base(path), "closed pi bridge record", maxEventText, 0o600)
	if err != nil {
		return err
	}
	if !exists {
		return os.ErrNotExist
	}
	return json.Unmarshal(data, target)
}

func readRetainedLiveness(path string) (*livenessRecord, error) {
	var record livenessRecord
	if err := readRetainedJSON(path, &record); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	if record.Protocol != ProtocolV1 || record.Live && record.PID <= 0 {
		return nil, errors.New("invalid liveness record")
	}
	return &record, nil
}

func inspectRetainedRequest(dir, ref string) error {
	if _, _, _, err := protocol.DecodeRef(ref); err != nil {
		return err
	}
	data, exists, err := ownedfile.ReadSetting(filepath.Join(dir, "requests"), ref+".json", "closed pi bridge request", maxEventText, 0o600)
	if err != nil {
		return err
	}
	if !exists {
		return os.ErrNotExist
	}
	shutdown, generation, err := inspectRetainedShutdownRequest(data, ref)
	if err != nil {
		return err
	}
	if !shutdown {
		var req deliverRequest
		if err := json.Unmarshal(data, &req); err != nil {
			return err
		}
		if req.Ref != ref || req.Text == "" || req.DeliverAs == "" || req.BridgeRevision <= 0 || !validRetainedRequestTimes(req.CreatedAt, req.NotAfter) {
			return errors.New("request is not a supported delivery")
		}
		rc, err := (bridgeDir{dir: dir, names: piWire}).readReceipt(ref)
		if err != nil {
			return fmt.Errorf("delivery receipt: %w", err)
		}
		if rc == nil || rc.Ref != ref || rc.Protocol != ProtocolV1 || rc.SessionGeneration == "" {
			return errors.New("delivery receipt does not match its request")
		}
	}
	events, err := (bridgeDir{dir: dir, names: piWire}).readEvents(ref)
	if err != nil {
		return err
	}
	for _, event := range events {
		if event.Ref != ref {
			continue
		}
		switch event.Event {
		case "completed", "failed", "cancelled", "refused", "uncertain":
			if shutdown && (event.Kind != "shutdown" || event.SessionGeneration != generation) {
				return errors.New("shutdown terminal event does not match its request")
			}
			return nil
		}
	}
	return errors.New("request has no terminal event")
}

func inspectRetainedShutdownRequest(data []byte, ref string) (bool, string, error) {
	var req shutdownRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return false, "", err
	}
	if req.Kind == "" && req.Protocol == "" {
		return false, "", nil
	}
	if req.Kind != "shutdown" || req.Protocol != ProtocolV1 || req.Ref != ref || req.BridgeRevision < ShutdownBridgeRevision || !validGeneration(req.SessionGeneration) || req.CreatedAt == "" || req.NotAfter == "" {
		return false, "", errors.New("request is not a supported shutdown")
	}
	if !validRetainedRequestTimes(req.CreatedAt, req.NotAfter) {
		return false, "", errors.New("shutdown has invalid timestamps")
	}
	return true, req.SessionGeneration, nil
}

func validRetainedRequestTimes(created, deadline string) bool {
	if created == "" || deadline == "" {
		return false
	}
	for _, stamp := range []string{created, deadline} {
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
			return false
		}
	}
	return true
}
