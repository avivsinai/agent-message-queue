package pi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

const maxRetainedEventLogBytes = 64 << 20

// InspectClosedResidue proves that a stopped Pi bridge has no open delivery.
// Doorbell, urgent-steering and activity records are host-local evidence; the
// mail they concern remains in the mailbox. The caller separately checks live
// queue writers before moving the root.
func InspectClosedResidue(root *fsq.DeliveryRoot, handle string) error {
	if root == nil {
		return errors.New("missing pinned session root")
	}
	dir := bridgePath("", handle, piWire)
	entries, err := readRetainedDirectory(root, dir, true)
	if err != nil || entries == nil {
		return err
	}
	stopped, err := retainedBridgeStopped(root, dir)
	if err != nil {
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
		if name != "bridge.liveness" && name != "pending.md" && !validRetainedTempName(name, stopped) {
			if pid, ok := strings.CutPrefix(name, "granted-guard."); !ok || !strings.HasSuffix(pid, ".json") || strings.TrimSuffix(pid, ".json") == "" {
				return fmt.Errorf("unexpected pi bridge file %s", name)
			}
		}
		if name == "pending.md" && !stopped {
			return errors.New("pending.md requires a stopped bridge")
		}
		if err := checkRetainedRegular(root, filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	for _, sub := range []string{"requests", "receipts", "events", "cancels", "doorbell", "activity"} {
		names, err := readRetainedDirectory(root, filepath.Join(dir, sub), false)
		if err != nil {
			return err
		}
		for _, entry := range names {
			name := entry.Name()
			pathName := name
			switch sub {
			case "requests":
				if stopped && fsq.IsCreateNewTempName(name) {
					break
				}
				ref, ok := strings.CutSuffix(name, ".json")
				if !ok {
					return errors.New("unexpected request file " + name)
				}
				if err := inspectRetainedRequest(root, dir, ref); err != nil {
					return fmt.Errorf("requests/%s: %w", name, err)
				}
			case "receipts":
				if stopped && fsq.IsCreateNewTempName(name) {
					break
				}
				ref, ok := strings.CutSuffix(name, ".json")
				if !ok {
					return fmt.Errorf("unexpected receipts file %s", name)
				}
				if err := inspectRetainedReceipt(root, dir, ref); err != nil {
					return fmt.Errorf("receipts/%s: %w", name, err)
				}
				if err := inspectRetainedRequest(root, dir, ref); err != nil {
					return fmt.Errorf("orphan receipt %s: %w", name, err)
				}
			case "events":
				if stopped && fsq.IsCreateNewTempName(name) {
					break
				}
				if !validExchangeFilename(sub, name) {
					return fmt.Errorf("unexpected events file %s", name)
				}
				if _, err := readRetainedFile(root, filepath.Join(dir, sub, name), maxRetainedEventLogBytes); err != nil {
					return fmt.Errorf("events/%s: %w", name, err)
				}
			case "cancels":
				if validRetainedTempName(name, stopped) || stopped && fsq.IsCreateNewTempName(name) {
					break
				}
				if !validExchangeFilename(sub, name) {
					return fmt.Errorf("unexpected cancels file %s", name)
				}
				var cancel cancelRecord
				if err := readRetainedJSON(root, filepath.Join(dir, sub, name), &cancel); err != nil {
					return err
				}
				if cancel.Protocol != ProtocolV1 || cancel.Ref != strings.TrimSuffix(name, ".json") {
					return errors.New("cancel identity does not match its file name")
				}
				if _, err := time.Parse(time.RFC3339Nano, cancel.At); err != nil {
					return errors.New("cancel has an invalid timestamp")
				}
			case "doorbell":
				if !validDoorbellFilename(name) && !validRetainedDoorbellTemp(name, stopped) {
					return fmt.Errorf("unexpected doorbell file %s", name)
				}
			case "activity":
				name = strings.TrimSuffix(name, ".tmp")
				session, ok := strings.CutSuffix(name, ".jsonl")
				if !ok || !harness.ValidPiSessionID(session) || strings.HasSuffix(entry.Name(), ".tmp") && !stopped {
					return fmt.Errorf("invalid activity filename %s", name)
				}
			}
			if err := checkRetainedRegular(root, filepath.Join(dir, sub, pathName)); err != nil {
				return err
			}
		}
	}
	for _, sub := range []string{"urgent-steer", "gate-dialogs"} {
		if err := inspectRetainedNestedRecords(root, filepath.Join(dir, sub), sub == "urgent-steer", stopped); err != nil {
			return err
		}
	}
	return nil
}

func readRetainedDirectory(root *fsq.DeliveryRoot, dir string, allowDirectories bool) ([]os.DirEntry, error) {
	entries, err := root.ReadDir(dir)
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

func checkRetainedRegular(root *fsq.DeliveryRoot, path string) error {
	info, err := root.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || !fsq.SingleLink(info) {
		return fmt.Errorf("pi bridge record %s is not a single-link regular file", path)
	}
	return nil
}

func inspectRetainedNestedRecords(root *fsq.DeliveryRoot, dir string, generations, stopped bool) error {
	entries, err := readRetainedDirectory(root, dir, generations)
	if err != nil || entries == nil {
		return err
	}
	if !generations {
		return inspectRetainedNestedFiles(root, dir, "", entries, stopped)
	}
	for _, generation := range entries {
		if !generation.IsDir() || !validGeneration(generation.Name()) {
			return fmt.Errorf("unexpected entry %s/%s", dir, generation.Name())
		}
		names, err := readRetainedDirectory(root, filepath.Join(dir, generation.Name()), false)
		if err != nil {
			return err
		}
		if err := inspectRetainedNestedFiles(root, filepath.Join(dir, generation.Name()), generation.Name(), names, stopped); err != nil {
			return err
		}
	}
	return nil
}

func inspectRetainedNestedFiles(root *fsq.DeliveryRoot, dir, generation string, entries []os.DirEntry, stopped bool) error {
	for _, entry := range entries {
		name := entry.Name()
		if stopped && (validRetainedTempName(name, true) || generation != "" && fsq.IsCreateNewTempName(name)) {
			if err := checkRetainedRegular(root, filepath.Join(dir, name)); err != nil {
				return err
			}
			continue
		}
		id, ok := strings.CutSuffix(name, ".json")
		if !ok {
			return fmt.Errorf("unexpected file %s/%s", dir, name)
		}
		if generation == "" {
			if len(id) != 36 || strings.Count(id, "-") != 4 || strings.Trim(id, "0123456789abcdef-") != "" {
				return fmt.Errorf("unexpected gate-dialog file %s/%s", dir, name)
			}
		} else {
			terminal := false
			if suffix, hasSuffix := strings.CutSuffix(id, ".result"); hasSuffix {
				id, terminal = suffix, true
			} else if suffix, hasSuffix := strings.CutSuffix(id, ".observed"); hasSuffix {
				id, terminal = suffix, true
			}
			if len(id) != 16 || strings.Trim(id, "0123456789abcdef") != "" {
				return fmt.Errorf("unexpected file %s/%s", dir, name)
			}
			if !stopped && !terminal {
				return fmt.Errorf("urgent-steer request %s has no terminal result", name)
			}
		}
		if err := checkRetainedRegular(root, filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func validRetainedTempName(name string, stopped bool) bool {
	if !stopped {
		return false
	}
	rest, ok := strings.CutPrefix(name, ".tmp-")
	if !ok {
		return false
	}
	pid, uuid, ok := strings.Cut(rest, "-")
	if !ok {
		return false
	}
	n, err := strconv.Atoi(pid)
	return err == nil && n > 0 && validUUID(uuid)
}

func validUUID(value string) bool {
	if len(value) != 36 || strings.Count(value, "-") != 4 {
		return false
	}
	for i, char := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if char != '-' {
				return false
			}
		} else if !strings.ContainsRune("0123456789abcdefABCDEF", char) {
			return false
		}
	}
	return true
}

func validRetainedDoorbellTemp(name string, stopped bool) bool {
	if !stopped || !strings.HasSuffix(name, ".turn.json.tmp") {
		return false
	}
	attempt := strings.TrimSuffix(strings.TrimPrefix(name, "."), ".turn.json.tmp")
	return validDoorbellFilename(attempt + ".turn.json")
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

func readRetainedJSON(root *fsq.DeliveryRoot, path string, target any) error {
	data, err := readRetainedFile(root, path, maxEventText)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}

func readRetainedFile(root *fsq.DeliveryRoot, path string, max int64) ([]byte, error) {
	file, info, err := root.OpenRegularNoFollow(path)
	if err != nil {
		return nil, err
	}
	if info.Mode().Perm() != 0o600 || !fsq.SingleLink(info) {
		_ = file.Close()
		return nil, fmt.Errorf("%s is not a single-link 0600 record", path)
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, max)
	}
	return data, nil
}

// A clean bridge exit records live:false with a fresh timestamp; it needs no
// age limit. Crash evidence remains live:true and must be stale by both mtime
// and recorded heartbeat time. A same-PID process with a different start token
// is not the recorded bridge. The absent-PID path must inspect the recorded
// identity: HolderOf itself refuses a process that has already exited.
func retainedBridgeStopped(root *fsq.DeliveryRoot, dir string) (bool, error) {
	path := filepath.Join(dir, "bridge.liveness")
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var record livenessRecord
	if err := readRetainedJSON(root, path, &record); err != nil {
		return false, err
	}
	reportedAt, err := time.Parse(time.RFC3339Nano, record.At)
	if record.Protocol != ProtocolV1 || record.PID <= 0 || err != nil {
		return false, errors.New("invalid liveness record; start the seat again, then close it")
	}
	if record.Live {
		if age := time.Since(info.ModTime()); age < heartbeatMaxAge || age < 0 {
			return false, errors.New("bridge liveness is not yet stale; start the seat again, then close it")
		}
		if time.Since(reportedAt) < heartbeatMaxAge || time.Now().Before(reportedAt) {
			return false, errors.New("bridge heartbeat is not yet stale; start the seat again, then close it")
		}
	}
	holder, err := launch.HolderOf(record.PID)
	if err == nil && record.ProcessStart != "" && holder.ProcessStart != "" && record.ProcessStart != holder.ProcessStart {
		return true, nil
	}
	state, why := launch.InspectHolder(launch.LocalHolder(record.PID, record.ProcessStart, ""))
	if state != launch.LeaseStale {
		return false, fmt.Errorf("pi bridge process is not proven stopped: %s", why)
	}
	return true, nil
}

func inspectRetainedReceipt(root *fsq.DeliveryRoot, dir, ref string) error {
	if _, _, _, err := protocol.DecodeRef(ref); err != nil {
		return err
	}
	var record receipt
	if err := readRetainedJSON(root, filepath.Join(dir, "receipts", ref+".json"), &record); err != nil {
		return err
	}
	if record.Protocol != ProtocolV1 || record.Ref != ref || !validGeneration(record.SessionGeneration) {
		return errors.New("receipt identity does not match its file name")
	}
	return nil
}

func inspectRetainedRequest(root *fsq.DeliveryRoot, dir, ref string) error {
	if _, _, _, err := protocol.DecodeRef(ref); err != nil {
		return err
	}
	data, err := readRetainedFile(root, filepath.Join(dir, "requests", ref+".json"), 6*maxEventText+4<<10)
	if err != nil {
		return err
	}
	var envelope struct {
		Protocol       string `json:"protocol"`
		Ref            string `json:"ref"`
		Kind           string `json:"kind"`
		BridgeRevision int    `json:"bridge_revision"`
		CreatedAt      string `json:"created_at"`
		NotAfter       string `json:"not_after"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		return err
	}
	if envelope.Protocol != ProtocolV1 || envelope.Ref != ref || envelope.BridgeRevision <= 0 || !validRetainedRequestTimes(envelope.CreatedAt, envelope.NotAfter) {
		return errors.New("request envelope is not supported")
	}
	shutdown := envelope.Kind == "shutdown"
	generation := ""
	if shutdown {
		generation, err = inspectRetainedShutdownRequest(data, ref)
	} else {
		var req deliverRequest
		if err = json.Unmarshal(data, &req); err == nil && (req.Text == "" || req.DeliverAs == "") {
			err = errors.New("request is not a supported delivery")
		}
	}
	if err != nil {
		return err
	}
	data, err = readRetainedFile(root, filepath.Join(dir, "events", ref+".jsonl"), maxRetainedEventLogBytes)
	if err != nil {
		return err
	}
	for _, line := range bytes.Split(data, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var event event
		if err := json.Unmarshal(line, &event); err != nil {
			return err
		}
		if event.Protocol != ProtocolV1 {
			return errors.New("event protocol does not match the bridge")
		}
		if event.Ref != ref {
			return errors.New("event ref does not match its file name")
		}
		switch event.Event {
		case "completed", "failed", "cancelled", "refused", "uncertain":
			if shutdown && event.Event == "completed" && (event.Kind != "shutdown" || event.SessionGeneration != generation) {
				return errors.New("shutdown terminal event does not match its request")
			}
			if event.Event == "refused" {
				return nil
			}
			if err := inspectRetainedReceipt(root, dir, ref); err != nil {
				return fmt.Errorf("delivery receipt: %w", err)
			}
			return nil
		}
	}
	return errors.New("request has no terminal event")
}

func inspectRetainedShutdownRequest(data []byte, ref string) (string, error) {
	var req shutdownRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return "", err
	}
	if req.Kind != "shutdown" || req.Protocol != ProtocolV1 || req.Ref != ref || req.BridgeRevision < ShutdownBridgeRevision || !validGeneration(req.SessionGeneration) || !validRetainedRequestTimes(req.CreatedAt, req.NotAfter) {
		return "", errors.New("request is not a supported shutdown")
	}
	return req.SessionGeneration, nil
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
