package instruction

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/avivsinai/agent-message-queue/internal/displayid"
	"github.com/avivsinai/agent-message-queue/internal/format"
	"github.com/avivsinai/agent-message-queue/internal/fsq"
	"github.com/avivsinai/agent-message-queue/internal/harness"
	"github.com/avivsinai/agent-message-queue/internal/thread"
)

const (
	DefaultMaxRecords     = 256
	DefaultMaxAge         = 7 * 24 * time.Hour
	MaxPromptBytes        = 1 << 20
	maxCaptureConfigBytes = 64 << 10
)

var ErrCaptureLimit = errors.New("owner evidence retention limit requires pruning")

const captureHarnessUnsupported = "capture_harness_unsupported"

// supportedCaptureHarnesses is the writer list used by instruction configure.
var supportedCaptureHarnesses = []string{"claude", "pi", "agy"}

// readerCaptureHarnesses also accepts formats whose writer ships in a later
// release. Reading a newer config must not make the older writer offer it.
var readerCaptureHarnesses = []string{"claude", "pi", "agy", "codex"}

// SupportedCaptureHarnesses returns the harness identifiers accepted by
// `amq instruction configure --harness`. Callers must treat the result as
// read-only.
func SupportedCaptureHarnesses() []string {
	out := make([]string, len(supportedCaptureHarnesses))
	copy(out, supportedCaptureHarnesses)
	return out
}

func isReadableCaptureHarness(name string) bool {
	return slices.Contains(readerCaptureHarnesses, name)
}

// CaptureConfig names exactly which native terminal the operator enabled.
// This is settings metadata, never an instruction or instruction store.
type CaptureConfig struct {
	Schema        int    `json:"schema"`
	Enabled       bool   `json:"enabled"`
	Seat          string `json:"seat"`
	RootNamespace string `json:"root_namespace"`
	Harness       string `json:"harness"`
	NativeSession string `json:"native_session"`
	TargetID      string `json:"target_id"`
	Instance      string `json:"instance"`
	MaxRecords    int    `json:"max_records"`
	MaxAgeSeconds int64  `json:"max_age_seconds"`
}

// TerminalInput is a raw native callback. Interactive prevents Pi RPC and
// extension messages from being described as owner terminal input.
type TerminalInput struct {
	Harness          string    `json:"harness"`
	NativeSession    string    `json:"native_session"`
	Seat             string    `json:"seat"`
	TargetID         string    `json:"target_id"`
	Instance         string    `json:"instance"`
	EventID          string    `json:"event_id"`
	Interactive      bool      `json:"interactive"`
	Words            string    `json:"words"`
	ObservedAt       time.Time `json:"observed_at"`
	SourceBodySHA256 string    `json:"source_body_sha256,omitempty"`
}

// HasInjectedWakeLine identifies a wake line inside otherwise typed input,
// including one followed by more typed text. Exact wake lines remain quiet.
// Comparison never changes the body or digest of an accepted prompt.
func HasInjectedWakeLine(words string) bool {
	wakeText := nativeInputComparisonText(words)
	if harness.IsDoorbell(wakeText) || wakeText == harness.FallbackDoorbell || wakeText == ": "+harness.FallbackDoorbell || wakeText == harness.UrgentSteerLine {
		return false
	}
	wakePrefix := harness.StartsWithDoorbell(wakeText) ||
		strings.HasPrefix(wakeText, harness.FallbackDoorbell) ||
		strings.HasPrefix(wakeText, ": "+harness.FallbackDoorbell) ||
		strings.HasPrefix(wakeText, harness.UrgentSteerLine)
	if harness.WakeTurnClass(wakeText) == harness.Doorbell && !wakePrefix {
		return false
	}
	return wakePrefix ||
		slices.ContainsFunc(strings.Split(wakeText, "\n"), harness.IsDoorbell) ||
		strings.HasSuffix(words, "\r\n"+harness.Doorbell) ||
		strings.Contains(wakeText, "\n"+harness.UrgentSteerLine)
}

// nativeInputComparisonText removes whitespace and BOM to a fixed point in
// one pass. It is only a classifier's view; input bytes remain unchanged.
func nativeInputComparisonText(words string) string {
	return strings.TrimFunc(words, func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' })
}

// CaptureResult tells the native adapter how it handled the input. It carries
// the new message ID, not a copy of the owner's prompt into logs or notices.
type CaptureResult struct {
	Captured bool   `json:"captured"`
	ID       string `json:"id,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Pruned   int    `json:"pruned,omitempty"`
}

func defaultCaptureConfig(root *fsq.DeliveryRoot, seat string) CaptureConfig {
	return CaptureConfig{Schema: CaptureSchema, Seat: seat, RootNamespace: root.Base(),
		MaxRecords: DefaultMaxRecords, MaxAgeSeconds: int64(DefaultMaxAge / time.Second)}
}

func captureConfigPath(seat string) string {
	return filepath.Join("agents", seat, "extensions", "instructions", "capture.json")
}

// CaptureConfigIssue is local to one seat and does not invalidate other seats.
type CaptureConfigIssue struct {
	Seat string
	Err  error
}

// CaptureConfigs reads current seat configurations in one pinned root snapshot.
// After the directory read, more than 512 entries fails closed for every seat.
func CaptureConfigs(root *fsq.DeliveryRoot) ([]CaptureConfig, []CaptureConfigIssue, error) {
	const maxCaptureSeats = 512
	entries, err := root.ReadDir("agents")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if len(entries) > maxCaptureSeats {
		return nil, nil, fmt.Errorf("capture seat scan exceeds %d entries", maxCaptureSeats)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	configs := make([]CaptureConfig, 0, len(entries))
	var issues []CaptureConfigIssue
	for _, entry := range entries {
		seat := entry.Name()
		if !entry.IsDir() || fsq.ValidateHandle(seat) != nil {
			continue
		}
		cfg, err := ReadCaptureConfig(root, seat)
		if err != nil {
			issues = append(issues, CaptureConfigIssue{Seat: seat, Err: err})
			continue
		}
		configs = append(configs, cfg)
	}
	return configs, issues, nil
}

// EnabledCaptureConflict returns the other seat with the same enabled terminal
// (harness, native session, target), whatever its attachment instance.
// Malformed peer files remain local to those seats.
func EnabledCaptureConflict(root *fsq.DeliveryRoot, candidate CaptureConfig) (string, error) {
	configs, _, err := CaptureConfigs(root)
	if err != nil {
		return "", err
	}
	for _, cfg := range configs {
		if cfg.Seat != candidate.Seat && cfg.Enabled && cfg.Harness == candidate.Harness &&
			cfg.NativeSession == candidate.NativeSession && cfg.TargetID == candidate.TargetID {
			return cfg.Seat, nil
		}
	}
	return "", nil
}

// ReadCaptureConfig reloads settings on every call. An absent file is disabled,
// not enabled with a default seat. A malformed file is never treated as disabled.
// Settings that decode but are not valid here are returned with the error; the
// zero value with an error means that the file could not be read or decoded.
func ReadCaptureConfig(root *fsq.DeliveryRoot, seat string) (CaptureConfig, error) {
	if err := fsq.ValidateHandle(seat); err != nil {
		return CaptureConfig{}, err
	}
	var data []byte
	err := withCapturePath(root, false, func(dir *fsq.DeliveryRoot) error {
		var err error
		data, err = dir.ReadRegularNoFollow("capture.json")
		return err
	}, "agents", seat, "extensions", "instructions")
	if errors.Is(err, os.ErrNotExist) {
		return defaultCaptureConfig(root, seat), nil
	}
	if err != nil {
		return CaptureConfig{}, err
	}
	if len(data) > maxCaptureConfigBytes {
		return CaptureConfig{}, fmt.Errorf("capture settings exceed %d bytes", maxCaptureConfigBytes)
	}
	cfg, err := decodeCaptureConfig(data, defaultCaptureConfig(root, seat))
	if err != nil {
		return CaptureConfig{}, err
	}
	return cfg, cfg.validate(root, seat, false)
}

func (cfg CaptureConfig) validate(root *fsq.DeliveryRoot, seat string, writer bool) error {
	if cfg.Schema != CaptureSchema {
		return fmt.Errorf("unsupported capture settings schema %d", cfg.Schema)
	}
	if err := fsq.ValidateHandle(seat); err != nil || cfg.Seat != seat {
		return fmt.Errorf("capture seat does not match its mailbox")
	}
	if filepath.Clean(cfg.RootNamespace) != root.Base() {
		return fmt.Errorf("capture root does not match the authorized root")
	}
	if cfg.MaxRecords < 1 || cfg.MaxRecords > DefaultMaxRecords {
		return fmt.Errorf("max_records must be between 1 and %d", DefaultMaxRecords)
	}
	if cfg.MaxAgeSeconds < 1 || cfg.MaxAgeSeconds > int64(365*24*time.Hour/time.Second) {
		return fmt.Errorf("max_age_seconds must be between 1 and one year")
	}
	if cfg.Harness != "" {
		supported := isReadableCaptureHarness(cfg.Harness)
		if writer && cfg.Enabled {
			supported = slices.Contains(supportedCaptureHarnesses, cfg.Harness)
		}
		if !supported {
			return fmt.Errorf("unsupported capture harness %q", cfg.Harness)
		}
	}
	if cfg.Enabled && seat == thread.HumanHandle {
		return fmt.Errorf("capture seat must be an owner-facing lead, not the reserved %q handle", thread.HumanHandle)
	}
	if !cfg.Enabled {
		return nil
	}
	if cfg.Harness == "" || cfg.NativeSession == "" || cfg.TargetID == "" || cfg.Instance == "" {
		return fmt.Errorf("enabled capture requires a complete native terminal binding")
	}
	for name, value := range map[string]string{"native_session": cfg.NativeSession, "target_id": cfg.TargetID, "instance": cfg.Instance} {
		if len(value) > 512 || containsControl(value) {
			return fmt.Errorf("capture setting %s is invalid", name)
		}
	}
	return nil
}

// WriteCaptureConfig changes only configuration after reloading and applying
// the same binding checks as capture. The caller must be an unpinned owner.
func WriteCaptureConfig(root *fsq.DeliveryRoot, cfg CaptureConfig) error {
	if err := cfg.validate(root, cfg.Seat, true); err != nil {
		return err
	}
	return WithOwnerEvidenceLock(root, func() error {
		if err := cfg.validate(root, cfg.Seat, true); err != nil {
			return err
		}
		if cfg.Enabled {
			conflict, err := EnabledCaptureConflict(root, cfg)
			if err != nil {
				return err
			}
			if conflict != "" {
				return fmt.Errorf("terminal is already enabled for owner capture by seat %q", conflict)
			}
		}
		data, err := json.MarshalIndent(cfg, "", "  ")
		if err != nil {
			return err
		}
		return withCapturePath(root, true, func(dir *fsq.DeliveryRoot) error {
			_, err = dir.WriteFileAtomic(".", "capture.json", append(data, '\n'), 0o600)
			return err
		}, "agents", cfg.Seat, "extensions", "instructions")
	})
}

// openCapturePath keeps every directory traversal inside direct, non-symlink
// child capabilities. It is the only capture path that creates settings folders.
func openCapturePath(root *fsq.DeliveryRoot, create bool, components ...string) (*fsq.DeliveryRoot, error) {
	current := root
	for _, component := range components {
		var next *fsq.DeliveryRoot
		var err error
		if create {
			next, err = current.OpenOrCreateDirectChild(component, 0o700)
		} else {
			next, err = current.OpenDirectChild(component)
		}
		if err != nil {
			if current != root {
				_ = current.Close()
			}
			return nil, err
		}
		if current != root {
			_ = current.Close()
		}
		current = next
	}
	return current, nil
}

func closeCapturePath(root, directory *fsq.DeliveryRoot) {
	if directory != root {
		_ = directory.Close()
	}
}

func withCapturePath(root *fsq.DeliveryRoot, create bool, visit func(*fsq.DeliveryRoot) error, components ...string) error {
	directory, err := openCapturePath(root, create, components...)
	if err != nil {
		return err
	}
	defer closeCapturePath(root, directory)
	return visit(directory)
}

// Capture waits longer than lifecycle commits because its observer is
// asynchronous. The bound remains below the native receiver's four-second timeout.
const captureLockWait = 2 * time.Second

func captureMatchesProof(record Record, words string, expected Capture) bool {
	return record.Words == words && record.Kind == format.KindEvent && record.Capture != nil && reflect.DeepEqual(*record.Capture, expected)
}

func finishStagedCapture(root *fsq.DeliveryRoot, input TerminalInput, expected Capture, out CaptureResult) (CaptureResult, error) {
	deadline := time.Now().Add(capturePruneBudget)
	for time.Now().Before(deadline) {
		active, err := ownerEvidenceCleanupActive(root)
		if err != nil {
			retentionLogger.Printf("capture %s is staged; cleanup state check failed: %v", input.EventID, err)
			return out, nil
		}
		if !active {
			break
		}
		time.Sleep(cleanupPruneYield)
	}
	if active, err := ownerEvidenceCleanupActive(root); err != nil || active {
		return out, nil
	}
	err := withOwnerEvidenceCaptureLock(root, capturePruneLockWait, func() error {
		record, err := lookupCaptureRecord(root, input.EventID)
		if err != nil {
			return err
		}
		if !captureMatchesProof(record, input.Words, expected) {
			return errors.New("staged capture readback changed owner words or proof")
		}
		if proof := record.Verify(); !proof.OwnerVerified {
			return errors.New("staged capture did not read back as verified")
		}
		out = CaptureResult{Captured: true, ID: record.ID}
		return nil
	})
	if err != nil {
		retentionLogger.Printf("capture %s remains staged: %v", input.EventID, err)
		out.Reason = "capture_staged"
	}
	return out, nil
}

// CaptureTerminal writes a raw terminal observation, not an instruction. The
// input's observation time supplies both the evidence and message timestamps.
func CaptureTerminal(root *fsq.DeliveryRoot, input TerminalInput) (CaptureResult, error) {
	out, err := captureTerminalWithPruneBudget(root, input, capturePruneBudget)
	if err == nil && out.Captured && out.Reason == "" {
		if _, aliasErr := displayid.AllocateRecord(root, displayid.KindOwnerRecord, input.EventID); aliasErr != nil && !displayid.Deferred(aliasErr) {
			retentionLogger.Printf("capture %s is saved; display alias deferred: %v", input.EventID, aliasErr)
		}
	}
	return out, err
}

func captureTerminalWithPruneBudget(root *fsq.DeliveryRoot, input TerminalInput, pruneBudget time.Duration) (CaptureResult, error) {
	var out CaptureResult
	if input.Harness == "" || input.Seat == "" || !input.Interactive {
		return out, fmt.Errorf("capture requires a named harness, owner-facing seat and interactive input")
	}
	sourceText := nativeInputComparisonText(input.Words)
	if strings.HasPrefix(sourceText, "<cross-session-message") {
		out.Reason = "amq_injected_input"
		return out, nil
	}
	cfg, err := ReadCaptureConfig(root, input.Seat)
	if err != nil {
		return out, err
	}
	if !cfg.Enabled {
		out.Reason = "capture_disabled"
		return out, nil
	}
	if !slices.Contains(supportedCaptureHarnesses, input.Harness) {
		out.Reason = captureHarnessUnsupported
		return out, nil
	}
	if input.SourceBodySHA256 == "" {
		input.SourceBodySHA256 = Digest(input.Words)
	}
	proof, data, reason, err := prepareCaptureMessage(root, cfg, input)
	if err != nil {
		return out, err
	}
	if reason != "" {
		out.Reason = reason
		return out, nil
	}
	if active, activeErr := ownerEvidenceCleanupActive(root); activeErr == nil && active {
		if err := stageCaptureMessage(root, input.EventID, data); err != nil {
			return out, err
		}
		out = CaptureResult{Captured: true, ID: root.Base() + "#" + input.EventID, Reason: "capture_staged"}
		return finishStagedCapture(root, input, proof, out)
	}
	wrote := false
	err = withOwnerEvidenceCaptureLock(root, captureLockWait, func() error {
		// Reload while serialized: a disable or rebinding won by the owner since
		// the first read prevents this write. Disabled never creates an outbox.
		cfg, err = ReadCaptureConfig(root, input.Seat)
		if err != nil {
			return err
		}
		if !cfg.Enabled {
			out.Reason = "capture_disabled"
			return nil
		}
		if !slices.Contains(supportedCaptureHarnesses, input.Harness) {
			out.Reason = captureHarnessUnsupported
			return nil
		}
		matches := input.Harness == cfg.Harness && input.NativeSession == cfg.NativeSession &&
			input.Seat == cfg.Seat && input.TargetID == cfg.TargetID && input.Instance == cfg.Instance &&
			input.Interactive && !input.ObservedAt.IsZero() && len(input.Words) <= MaxPromptBytes
		if !matches {
			return fmt.Errorf("terminal input does not match the enabled owner-facing lead binding")
		}
		// Restore crash-staged evidence before deciding whether this source event
		// already exists. Otherwise a same-ID capture could overwrite its outbox.
		if err := recoverStagedPruneEvidence(root, false); err != nil {
			return err
		}
		existing, err := lookupCaptureRecord(root, input.EventID)
		if err == nil {
			if existing.Words == input.Words && existing.Kind == format.KindEvent && existing.Capture != nil && reflect.DeepEqual(existing.Capture.Source, proof.Source) {
				if proof := existing.Verify(); !proof.OwnerVerified {
					return fmt.Errorf("existing capture fails verification: %s", proof.Reason)
				}
				out = CaptureResult{Captured: true, ID: existing.ID}
				return nil
			}
			return fmt.Errorf("source event %q has a different existing owner record", input.EventID)
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		err = withCapturePath(root, false, func(outbox *fsq.DeliveryRoot) error {
			_, err := outbox.WriteFileAtomic(".", input.EventID+".md", data, 0o600)
			return err
		}, "agents", thread.HumanHandle, "outbox", "sent")
		if err != nil {
			return err
		}
		readback, err := lookupCaptureRecord(root, input.EventID)
		if err != nil {
			return err
		}
		if !captureMatchesProof(readback, input.Words, proof) {
			return errors.New("capture readback changed owner words or proof")
		}
		if verification := readback.Verify(); !verification.OwnerVerified {
			return fmt.Errorf("capture proof did not read back as verified: %s", verification.Reason)
		}
		out = CaptureResult{Captured: true, ID: readback.ID}
		wrote = true
		return nil
	})
	if errors.Is(err, errOwnerEvidenceLockBusy) {
		if stageErr := stageCaptureMessage(root, input.EventID, data); stageErr != nil {
			return out, errors.Join(err, fmt.Errorf("stage capture: %w", stageErr))
		}
		out = CaptureResult{Captured: true, ID: root.Base() + "#" + input.EventID, Reason: "capture_staged"}
		return finishStagedCapture(root, input, proof, out)
	}
	if err != nil || !wrote {
		return out, err
	}
	// Housekeeping is best-effort only after the owner input is durable and
	// verified. Public cleanup owns a separate marker lock; when it is active,
	// capture leaves pruning to that pass instead of starting a competing plan.
	cleanupActive, cleanupErr := ownerEvidenceCleanupActive(root)
	if cleanupErr != nil {
		retentionLogger.Printf("capture %s is saved; cleanup state check failed: %v", out.ID, cleanupErr)
		return out, nil
	}
	if cleanupActive {
		return out, nil
	}
	// A separate, one-record transaction cannot hold the capture lock.
	sliceStarted := time.Time{}
	pruned, pruneErr := pruneEvidenceBatch(root, input.Seat, input.ObservedAt, input.EventID, false, false, nil, pruneBudget, func(commit func() error) error {
		if sliceStarted.IsZero() {
			sliceStarted = time.Now()
		}
		err := withOwnerEvidenceReadLock(root, capturePruneLockWait, commit)
		if time.Since(sliceStarted) >= cleanupPruneSlice {
			time.Sleep(cleanupPruneYield)
			sliceStarted = time.Time{}
		}
		return err
	})
	if pruneErr != nil {
		retentionLogger.Printf("capture %s is saved; retention pruning failed: %v", out.ID, pruneErr)
		return out, nil
	}
	out.Pruned = len(pruned)
	return out, nil
}

// unchangedEvidenceFile compares the complete record and the file identity
// after the original stat and read. A replacement retaining size or mtime does
// not pass. History cleanup calls this for the original and staged decisions.
func unchangedEvidenceFile(directory *fsq.DeliveryRoot, name string, expectedHeader format.Header, expectedBody string, expectedRaw []byte, original os.FileInfo) error {
	raw, msg, err := format.ReadMessageBytesRoot(directory, name)
	if err == nil && expectedRaw != nil && !bytes.Equal(raw, expectedRaw) {
		return fmt.Errorf("retention evidence bytes changed before removal")
	}
	if err != nil || !reflect.DeepEqual(msg.Header, expectedHeader) || msg.Body != expectedBody {
		return fmt.Errorf("retention evidence changed before removal")
	}
	check, err := directory.Stat(name)
	if err != nil || !os.SameFile(original, check) {
		return fmt.Errorf("retention evidence file changed before removal")
	}
	return nil
}

// pruneEvidence removes only proven terminal evidence with no reference from
// another owner message. Unknown records are retained, never assumed disposable.
func pruneEvidence(root *fsq.DeliveryRoot, cfg CaptureConfig, now time.Time, newID string, dryRun bool, approved map[string]CapturePruneApproval) ([]string, error) {
	selected, err := pruneEvidencePlan(root, cfg, now, newID, true, dryRun, approved, time.Time{})
	if err != nil {
		return nil, err
	}
	if !dryRun && len(selected) > 0 {
		id := selected[0].id
		selected = slices.DeleteFunc(selected, func(f pruneEvidenceFile) bool { return f.id != id })
		for _, f := range selected {
			if f.approvalErr != nil {
				return nil, f.approvalErr
			}
		}
	}
	return pruneEvidenceCopies(root, selected, dryRun)
}

const prunePlanWorkers = 16

type ownerHistoryHeaderResult struct {
	file       pruneEvidenceFile
	err        error
	ok         bool
	unreadable bool
}

func readOwnerHistoryHeaders(directory *fsq.DeliveryRoot, dir string, entries []os.DirEntry, deadline time.Time) ([]ownerHistoryHeaderResult, error) {
	results := make([]ownerHistoryHeaderResult, len(entries))
	jobs := make(chan int)
	errCh := make(chan error, 1)
	workers := min(prunePlanWorkers, len(entries))
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range jobs {
				if !deadline.IsZero() && time.Now().After(deadline) {
					select {
					case errCh <- errPruneBudgetExceeded:
					default:
					}
					continue
				}
				name := entries[i].Name()
				if entries[i].IsDir() || !strings.HasSuffix(name, ".md") || strings.HasPrefix(name, ".") {
					continue
				}
				path := filepath.Join(dir, name)
				// withCapturePath pins the parent before this batch. Nofollow
				// opens avoid per-file root stats; VerifyBase below rejects a
				// parent replacement before any result can be used.
				header, err := format.ReadHeaderFile(filepath.Join(directory.Base(), name))
				if err != nil {
					results[i] = ownerHistoryHeaderResult{file: pruneEvidenceFile{id: strings.TrimSuffix(name, ".md"), path: path}, err: fmt.Errorf("read owner history header %s: %w", path, err), unreadable: true}
					continue
				}
				file := pruneEvidenceFile{id: header.ID, path: path, header: header}
				if header.ID+".md" != name {
					file.id = strings.TrimSuffix(name, ".md")
					file.verificationErr = fmt.Errorf("owner history filename and header record IDs differ at %s", path)
				}
				results[i] = ownerHistoryHeaderResult{file: file, ok: true}
			}
		}()
	}
	for i := range entries {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if err := directory.VerifyBase(); err != nil {
		return nil, err
	}
	select {
	case err := <-errCh:
		return nil, err
	default:
	}
	return results, nil
}

func readPruneEvidenceDir(directory *fsq.DeliveryRoot, dir string, entries []os.DirEntry, deadline time.Time) ([]pruneEvidenceFile, error) {
	results, err := readOwnerHistoryHeaders(directory, dir, entries, deadline)
	if err != nil {
		return nil, err
	}
	files := make([]pruneEvidenceFile, 0, len(results))
	for _, result := range results {
		if result.unreadable {
			return nil, result.err
		}
		if result.ok {
			files = append(files, result.file)
		}
	}
	return files, nil
}

func ownerHistoryReadError(dir string, err error) error {
	return fmt.Errorf("read owner history files in %s: %w", dir, err)
}

func pruneEvidencePlan(root *fsq.DeliveryRoot, cfg CaptureConfig, now time.Time, newID string, reserveNew, dryRun bool, approved map[string]CapturePruneApproval, deadline time.Time) ([]pruneEvidenceFile, error) {
	if err := recoverStagedPruneEvidence(root, dryRun); err != nil {
		return nil, err
	}
	all := []pruneEvidenceFile{}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		if !deadline.IsZero() && time.Now().After(deadline) {
			return nil, errPruneBudgetExceeded
		}
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		directory, err := openCapturePath(root, false, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		readErr := func() error {
			defer closeCapturePath(root, directory)
			entries, err := directory.ReadDir(".")
			if err != nil {
				return fmt.Errorf("read owner history directory %s: %w", dir, err)
			}
			files, err := readPruneEvidenceDir(directory, dir, entries, deadline)
			if err != nil {
				return ownerHistoryReadError(dir, err)
			}
			all = append(all, files...)
			return nil
		}()
		if readErr != nil {
			return nil, readErr
		}
	}
	protected := map[string]bool{}
	for i, f := range all {
		if i%64 == 0 && !deadline.IsZero() && time.Now().After(deadline) {
			return nil, errPruneBudgetExceeded
		}
		for _, ref := range f.header.Refs {
			protected[ref] = true
		}
	}
	expired := map[string]bool{}
	surviving := 0
	seen := map[string]bool{}
	var candidates []Record
	verifiedByID := map[string]pruneEvidenceFile{}
	sentDir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	for i, f := range all {
		if i%64 == 0 && !deadline.IsZero() && time.Now().After(deadline) {
			return nil, errPruneBudgetExceeded
		}
		_, ownerInput := f.header.Context[CaptureContext]
		if f.verificationErr != nil || filepath.Dir(f.path) != sentDir || !ownerInput {
			continue
		}
		if seen[f.id] {
			continue
		}
		seen[f.id] = true
		raw, msg, err := format.ReadMessageBytesRoot(root, f.path)
		if err != nil {
			continue
		}
		r, err := canonicalPruneCaptureRecord(root, f.path, msg, f.id)
		if err != nil || r.Capture.Source.Seat != cfg.Seat {
			continue
		}
		if protected[r.MessageID] {
			continue
		}
		candidates = append(candidates, r)
		verifiedByID[r.MessageID] = pruneEvidenceFile{header: msg.Header, words: r.Words, raw: raw}
		at, err := time.Parse(time.RFC3339Nano, r.Created)
		if err == nil && at.Add(time.Duration(cfg.MaxAgeSeconds)*time.Second).Before(now) {
			expired[r.MessageID] = true
			continue
		}
		surviving++
	}
	removeIDs := map[string]bool{}
	for id := range expired {
		removeIDs[id] = true
	}
	reserve := 0
	if newID != "" && reserveNew {
		reserve = 1
	}
	if surviving > cfg.MaxRecords-reserve {
		slices.SortFunc(candidates, func(a, b Record) int {
			// These are known to parse: verification checked them before pruning.
			atA, _ := time.Parse(time.RFC3339Nano, a.Created)
			atB, _ := time.Parse(time.RFC3339Nano, b.Created)
			if delta := atA.Compare(atB); delta != 0 {
				return delta
			}
			return strings.Compare(a.MessageID, b.MessageID)
		})
		if !deadline.IsZero() && time.Now().After(deadline) {
			return nil, errPruneBudgetExceeded
		}
		for _, candidate := range candidates {
			if candidate.MessageID == newID {
				continue
			}
			if !removeIDs[candidate.MessageID] {
				removeIDs[candidate.MessageID] = true
				surviving--
			}
			if surviving <= cfg.MaxRecords-reserve {
				break
			}
		}
	}
	if surviving > cfg.MaxRecords-reserve {
		return nil, ErrCaptureLimit
	}
	// Discover parked copies first so mixed ordinary/parked groups share one
	// verified comparison source and one deletion decision.
	conflicts, err := selectPruneConflicts(root, cfg, now, removeIDs, protected, verifiedByID, newID, approved, deadline)
	if err != nil {
		return nil, err
	}
	var selected []pruneEvidenceFile
	for _, f := range all {
		if f.id == newID || !removeIDs[f.id] {
			continue
		}
		// Every physical copy must match the complete verified owner-sent
		// message, not merely its own header and a same-shaped body.
		verified, ok := verifiedByID[f.id]
		if !ok {
			f.verificationErr = errors.Join(f.verificationErr, fmt.Errorf("retention group %s has no verified owner-outbox source for copy %s", f.id, f.path))
		} else {
			f.header = verified.header
			f.words = verified.words
			f.raw = verified.raw
		}
		selected = append(selected, f)
	}
	selected = append(selected, conflicts...)
	if approved != nil {
		approvedGroups := map[string]bool{}
		groupErrors := map[string]error{}
		selectedPaths := map[string]bool{}
		for _, f := range selected {
			selectedPaths[f.path] = true
			if f.verificationErr != nil {
				groupErrors[f.id] = errors.Join(groupErrors[f.id], f.verificationErr)
			}
			approval, ok := approved[f.path]
			if !ok {
				continue
			}
			approvedGroups[f.id] = true
			switch {
			case approval.RecordID == "" || approval.SHA256 == "" || approval.FileIdentity == "":
				groupErrors[f.id] = errors.Join(groupErrors[f.id], fmt.Errorf("approved retention path %s has no record, byte, or file identity proof", f.path))
			case approval.RecordID != f.id:
				err := fmt.Errorf("approved retention record changed at %s", f.path)
				groupErrors[f.id] = errors.Join(groupErrors[f.id], err)
				groupErrors[approval.RecordID] = errors.Join(groupErrors[approval.RecordID], err)
				approvedGroups[approval.RecordID] = true
			case approval.SHA256 != Digest(string(f.raw)):
				groupErrors[f.id] = errors.Join(groupErrors[f.id], fmt.Errorf("approved retention bytes changed at %s", f.path))
			}
		}
		var missing []CapturePruneApproval
		for path, approval := range approved {
			if !selectedPaths[path] {
				approval.Path = path
				missing = append(missing, approval)
			}
		}
		slices.SortFunc(missing, func(a, b CapturePruneApproval) int {
			if delta := strings.Compare(a.RecordID, b.RecordID); delta != 0 {
				return delta
			}
			return strings.Compare(a.Path, b.Path)
		})
		for _, approval := range missing {
			id := approval.RecordID
			if id == "" {
				id = strings.TrimSuffix(filepath.Base(approval.Path), ".md")
				groupErrors[id] = errors.Join(groupErrors[id], fmt.Errorf("approved retention path %s has no record identity", approval.Path))
			}
			approvedGroups[id] = true
			groupErrors[id] = errors.Join(groupErrors[id], fmt.Errorf("approved retention path %s no longer verifies", approval.Path))
			selected = append(selected, pruneEvidenceFile{id: id, path: approval.Path})
		}
		for i := range selected {
			f := &selected[i]
			if !approvedGroups[f.id] {
				continue
			}
			approval, ok := approved[f.path]
			if !ok {
				groupErrors[f.id] = errors.Join(groupErrors[f.id], fmt.Errorf("retention copy group for %s differs from approved plan at %s", f.id, f.path))
			} else {
				f.approvedIdentity = approval.FileIdentity
			}
		}
		selected = slices.DeleteFunc(selected, func(f pruneEvidenceFile) bool { return !approvedGroups[f.id] })
		// Apply each group's complete error once, after every member was checked.
		reportedGroups := map[string]bool{}
		for i := range selected {
			id := selected[i].id
			if !reportedGroups[id] && groupErrors[id] != nil {
				selected[i].approvalErr = groupErrors[id]
				reportedGroups[id] = true
			}
		}
	}
	// File.ReadDir uses filesystem order. Stable oldest-first pruning keeps
	// the deletion point independent of the host filesystem and directory history.
	slices.SortFunc(selected, func(a, b pruneEvidenceFile) int {
		atA, _ := time.Parse(time.RFC3339Nano, a.header.Created)
		atB, _ := time.Parse(time.RFC3339Nano, b.header.Created)
		if delta := atA.Compare(atB); delta != 0 {
			return delta
		}
		if delta := strings.Compare(a.id, b.id); delta != 0 {
			return delta
		}
		return strings.Compare(a.path, b.path)
	})
	return selected, nil
}

// DecodeCaptureConfig validates that data is a well-formed capture.json.
// It checks structure only, not the host-specific binding (root namespace,
// terminal, process). Used by the zap scanner to skip capture.json on move.
func DecodeCaptureConfig(data []byte) (CaptureConfig, error) {
	return decodeCaptureConfig(data)
}

func decodeCaptureConfig(data []byte, base ...CaptureConfig) (CaptureConfig, error) {
	var cfg CaptureConfig
	if len(base) == 1 {
		cfg = base[0]
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, fmt.Errorf("parse capture settings: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return cfg, fmt.Errorf("capture settings contain a second JSON value")
		}
		return cfg, fmt.Errorf("parse trailing capture settings: %w", err)
	}
	return cfg, nil
}
