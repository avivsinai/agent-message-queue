package pi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/launch"
	"github.com/avivsinai/agent-message-queue/internal/remote/protocol"
)

const maxRetainedEventLogBytes = 64 << 20

// InspectClosedResidue proves that every process named by a Pi bridge's
// retained state is stopped and that no request lacks a terminal event.
// Other host-local files never travel with the queue; their formats belong
// to the bridge that wrote them, not to the queue scanner.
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
		name := entry.Name()
		if entry.IsDir() {
			switch name {
			case "requests", "receipts", "events", "cancels", "doorbell", "urgent-steer", "activity", "gate-dialogs":
			default:
				return fmt.Errorf("unexpected pi bridge directory %s", name)
			}
			continue
		}
		if strings.HasPrefix(name, ".") {
			if !stopped {
				return fmt.Errorf("unpublished pi bridge file %s requires a stopped bridge", name)
			}
			if err := checkRetainedRegular(root, filepath.Join(dir, name)); err != nil {
				return err
			}
			continue
		}
		switch {
		case name == "bridge.liveness":
		case strings.HasPrefix(name, "granted-guard.") && strings.HasSuffix(name, ".json"):
			if !stopped {
				return fmt.Errorf("granted guard %s requires a stopped bridge", name)
			}
			if err := inspectGrantedGuard(root, dir, name); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected pi bridge file %s", name)
		}
		if err := checkRetainedRegular(root, filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	for _, sub := range []string{"requests", "receipts", "events", "cancels", "doorbell", "activity", "gate-dialogs"} {
		if err := inspectRetainedFiles(root, filepath.Join(dir, sub), stopped); err != nil {
			return err
		}
	}
	entries, err = readRetainedDirectory(root, filepath.Join(dir, "urgent-steer"), true)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			return fmt.Errorf("unexpected urgent-steer entry %s", entry.Name())
		}
		if err := inspectRetainedFiles(root, filepath.Join(dir, "urgent-steer", entry.Name()), stopped); err != nil {
			return err
		}
	}
	return inspectRetainedRequests(root, dir)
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

func inspectRetainedFiles(root *fsq.DeliveryRoot, dir string, stopped bool) error {
	entries, err := readRetainedDirectory(root, dir, false)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") && !stopped {
			return fmt.Errorf("unpublished file %s/%s requires a stopped bridge", dir, entry.Name())
		}
		if err := checkRetainedRegular(root, filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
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

func inspectRetainedRequests(root *fsq.DeliveryRoot, dir string) error {
	entries, err := readRetainedDirectory(root, filepath.Join(dir, "requests"), false)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		ref, ok := strings.CutSuffix(name, ".json")
		if !ok {
			return fmt.Errorf("unexpected request file %s", name)
		}
		if err := inspectRetainedRequest(root, dir, ref); err != nil {
			return fmt.Errorf("requests/%s: %w", name, err)
		}
	}
	return nil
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
	stopped, why := recordedProcessStopped(record.PID, record.ProcessStart)
	if !stopped {
		return false, fmt.Errorf("pi bridge process is not proven stopped: %s", why)
	}
	return true, nil
}

func inspectGrantedGuard(root *fsq.DeliveryRoot, dir, name string) error {
	pidText := strings.TrimSuffix(strings.TrimPrefix(name, "granted-guard."), ".json")
	namePID, err := strconv.Atoi(pidText)
	if err != nil || namePID <= 0 {
		return fmt.Errorf("granted guard %s has an invalid pid", name)
	}
	var record struct {
		PID     int     `json:"pid"`
		Started float64 `json:"started"`
	}
	if err := readRetainedJSON(root, filepath.Join(dir, name), &record); err != nil {
		return fmt.Errorf("granted guard %s: %w", name, err)
	}
	if record.PID != namePID || record.Started <= 0 || math.IsNaN(record.Started) || math.IsInf(record.Started, 0) {
		return fmt.Errorf("granted guard %s does not match its process identity", name)
	}
	holder, err := launch.HolderOf(record.PID)
	if err == nil {
		started, startErr := launch.ProcessStartTime(holder)
		if startErr != nil {
			return fmt.Errorf("granted guard process %d start time is unavailable: %w", record.PID, startErr)
		}
		// Node's performance.timeOrigin may be later than the kernel fork
		// time after exec. Only a strictly later kernel start proves reuse.
		if started.Sub(time.Unix(0, int64(record.Started*float64(time.Second)))) > 2*time.Second {
			return nil
		}
	}
	state, why := launch.InspectHolder(launch.LocalHolder(record.PID, "", ""))
	if state != launch.LeaseStale {
		return fmt.Errorf("granted guard process %d is not proven stopped: %s", record.PID, why)
	}
	return nil
}

func recordedProcessStopped(pid int, processStart string) (bool, string) {
	holder, err := launch.HolderOf(pid)
	if err == nil && processStart != "" && holder.ProcessStart != "" && processStart != holder.ProcessStart {
		return true, ""
	}
	state, why := launch.InspectHolder(launch.LocalHolder(pid, processStart, ""))
	return state == launch.LeaseStale, why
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
	// A delivery names no protocol; only a request with a kind does.
	named := envelope.Protocol == ProtocolV1 || envelope.Protocol == "" && envelope.Kind == ""
	if !named || envelope.Ref != ref || envelope.BridgeRevision <= 0 || !validRetainedRequestTimes(envelope.CreatedAt, envelope.NotAfter) {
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
