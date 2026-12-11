package instruction

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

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

// ReadCaptureConfig reloads settings on every call. An absent file is disabled,
// not enabled with a default seat. A malformed file is never treated as disabled.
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
	cfg := defaultCaptureConfig(root, seat)
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return CaptureConfig{}, fmt.Errorf("parse capture settings: %w", err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return CaptureConfig{}, fmt.Errorf("capture settings contain a second JSON value")
		}
		return CaptureConfig{}, fmt.Errorf("parse trailing capture settings: %w", err)
	}
	return cfg, cfg.validate(root, seat)
}

func (cfg CaptureConfig) validate(root *fsq.DeliveryRoot, seat string) error {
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
	if cfg.Harness != "" && cfg.Harness != "claude" && cfg.Harness != "pi" {
		return fmt.Errorf("unsupported capture harness %q", cfg.Harness)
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
	if err := cfg.validate(root, cfg.Seat); err != nil {
		return err
	}
	return WithOwnerEvidenceLock(root, func() error {
		if err := cfg.validate(root, cfg.Seat); err != nil {
			return err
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

// withCapturePath keeps every directory traversal inside direct, non-symlink
// child capabilities. It is the only capture path that creates settings folders.
func withCapturePath(root *fsq.DeliveryRoot, create bool, visit func(*fsq.DeliveryRoot) error, components ...string) error {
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
			return err
		}
		if current != root {
			_ = current.Close()
		}
		current = next
	}
	defer func() {
		if current != root {
			_ = current.Close()
		}
	}()
	return visit(current)
}

// Capture waits longer than lifecycle commits because its observer is
// asynchronous. The bound remains below the Pi receiver's four-second timeout.
const captureLockWait = 2 * time.Second

// CaptureTerminal writes a raw terminal observation, not an instruction. The
// input's observation time supplies both the evidence and message timestamps.
func CaptureTerminal(root *fsq.DeliveryRoot, input TerminalInput) (CaptureResult, error) {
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
	if input.SourceBodySHA256 == "" {
		input.SourceBodySHA256 = Digest(input.Words)
	}
	wrote := false
	err = withOwnerEvidenceLock(root, captureLockWait, func() error {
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
		matches := input.Harness == cfg.Harness && input.NativeSession == cfg.NativeSession &&
			input.Seat == cfg.Seat && input.TargetID == cfg.TargetID && input.Instance == cfg.Instance &&
			input.Interactive && !input.ObservedAt.IsZero() && len(input.Words) <= MaxPromptBytes
		if !matches {
			return fmt.Errorf("terminal input does not match the enabled owner-facing lead binding")
		}
		if input.ObservedAt.After(time.Now().Add(time.Second)) {
			return fmt.Errorf("capture observation time is in the future")
		}
		if input.SourceBodySHA256 != Digest(input.Words) {
			return fmt.Errorf("native input words do not match the source body digest")
		}
		if strings.TrimSpace(input.Words) == "" {
			out.Reason = "empty_prompt"
			return nil
		}
		// Reuse the cross-harness wake grammar. BOM handling is confined to
		// wake comparison; source bytes and their digest are never normalized.
		wakeText := sourceText
		injectedWake := HasInjectedWakeLine(input.Words)
		if (harness.WakeTurnClass(wakeText) == harness.Doorbell && !injectedWake) || wakeText == harness.UrgentSteerLine {
			out.Reason = "amq_wake_notice"
			return nil
		}
		if injectedWake {
			out.Reason = "amq_injected_input"
			return nil
		}
		if err := fsq.ValidateMessageFilename(input.EventID + ".md"); err != nil {
			return fmt.Errorf("native source event ID: %w", err)
		}
		method := "input.interactive"
		if input.Harness == "claude" {
			method = "UserPromptSubmit"
		}
		proof := Capture{Schema: CaptureSchema, Type: captureType,
			CapturedAt: input.ObservedAt.UTC().Format(time.RFC3339Nano), BodySHA256: Digest(input.Words),
			Source: Source{Channel: ChannelTerminal, Harness: input.Harness, NativeSession: cfg.NativeSession,
				Seat: input.Seat, RootNamespace: root.Base(), TargetID: cfg.TargetID,
				Instance: cfg.Instance, EventID: input.EventID, Method: method}}
		msg := format.Message{Header: format.Header{Schema: format.CurrentSchema, ID: input.EventID,
			From: thread.HumanHandle, To: []string{thread.HumanHandle}, Thread: CaptureThread,
			Created: proof.CapturedAt, Kind: format.KindEvent, Priority: format.PriorityLow,
			Context: map[string]any{CaptureContext: proof}}, Body: input.Words}
		// Restore crash-staged evidence before deciding whether this source event
		// already exists. Otherwise a same-ID capture could overwrite its outbox.
		if err := recoverStagedPruneEvidence(root, false); err != nil {
			return err
		}
		existing, err := Lookup(root, root.Base(), input.EventID)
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
		data, err := msg.MarshalPreserveBody()
		if err != nil {
			return err
		}
		parsed, err := format.ParseMessage(data)
		if err != nil {
			return fmt.Errorf("capture round-trip: %w", err)
		}
		var decoded Capture
		if err := decodeCapture(parsed.Header.Context, &decoded); err != nil {
			return fmt.Errorf("capture proof round-trip: %w", err)
		}
		if parsed.Body != input.Words || parsed.Header.ID != msg.Header.ID ||
			parsed.Header.From != thread.HumanHandle || parsed.Header.Thread != CaptureThread ||
			parsed.Header.Kind != format.KindEvent || parsed.Header.Created != msg.Header.Created ||
			!reflect.DeepEqual(decoded, proof) {
			return errors.New("capture round-trip changed owner words or evidence")
		}
		err = withCapturePath(root, false, func(outbox *fsq.DeliveryRoot) error {
			_, err := outbox.WriteFileAtomic(".", input.EventID+".md", data, 0o600)
			return err
		}, "agents", thread.HumanHandle, "outbox", "sent")
		if err != nil {
			return err
		}
		readback, err := Lookup(root, root.Base(), input.EventID)
		if err != nil {
			return err
		}
		if proof := readback.Verify(); !proof.OwnerVerified {
			return fmt.Errorf("capture proof did not read back as verified: %s", proof.Reason)
		}
		out = CaptureResult{Captured: true, ID: readback.ID}
		wrote = true
		return nil
	})
	if err != nil || !wrote {
		return out, err
	}
	// Housekeeping is best-effort only after the owner input is durable and
	// verified. A separate, one-record transaction cannot hold the capture lock.
	var pruned []string
	pruneErr := withOwnerEvidenceLock(root, captureLockWait, func() error {
		latest, err := ReadCaptureConfig(root, input.Seat)
		if err != nil {
			return err
		}
		pruned, err = pruneEvidenceWithReserve(root, latest, input.ObservedAt, input.EventID, false, false, nil)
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
func unchangedEvidenceFile(directory *fsq.DeliveryRoot, name string, expectedHeader format.Header, expectedBody string, original os.FileInfo) error {
	msg, err := format.ReadMessageFileRoot(directory, name)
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
func pruneEvidence(root *fsq.DeliveryRoot, cfg CaptureConfig, now time.Time, newID string, dryRun bool, approved map[string]bool) ([]string, error) {
	return pruneEvidenceWithReserve(root, cfg, now, newID, true, dryRun, approved)
}

func pruneEvidenceWithReserve(root *fsq.DeliveryRoot, cfg CaptureConfig, now time.Time, newID string, reserveNew, dryRun bool, approved map[string]bool) ([]string, error) {
	if err := recoverStagedPruneEvidence(root, dryRun); err != nil {
		return nil, err
	}
	all := []pruneEvidenceFile{}
	for _, leaf := range []fsq.MailboxLeaf{fsq.MailboxInboxNew, fsq.MailboxInboxCur, fsq.MailboxOutboxSent} {
		dir := fsq.MailboxRootRelativePath(thread.HumanHandle, leaf)
		err := withCapturePath(root, false, func(directory *fsq.DeliveryRoot) error {
			entries, err := directory.ReadDir(".")
			if err != nil {
				return err
			}
			for _, entry := range entries {
				name := entry.Name()
				if entry.IsDir() || !strings.HasSuffix(name, ".md") || strings.HasPrefix(name, ".") {
					continue
				}
				header, err := format.ReadHeaderFileRoot(directory, name)
				if err != nil {
					// The complete words cannot be established from this file.
					// Omit it from prune candidates, not from the filesystem.
					continue
				}
				all = append(all, pruneEvidenceFile{id: header.ID, path: filepath.Join(dir, name), header: header})
			}
			return nil
		}, strings.Split(dir, string(filepath.Separator))...)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	protected := map[string]bool{}
	for _, f := range all {
		for _, ref := range f.header.Refs {
			protected[ref] = true
		}
	}
	expired := map[string]bool{}
	surviving := 0
	seen := map[string]bool{}
	var candidates []Record
	candidatesByID := map[string]Record{}
	sentDir := fsq.MailboxRootRelativePath(thread.HumanHandle, fsq.MailboxOutboxSent)
	for _, f := range all {
		_, ownerInput := f.header.Context[CaptureContext]
		if filepath.Dir(f.path) != sentDir || f.header.From != thread.HumanHandle ||
			f.header.Kind != format.KindEvent || f.header.Thread != CaptureThread || !ownerInput {
			continue
		}
		if seen[f.id] {
			continue
		}
		seen[f.id] = true
		r, err := Lookup(root, root.Base(), f.id)
		if err != nil {
			continue
		}
		if r.Type != "terminal_capture" || !r.Verify().OwnerVerified || r.Capture.Source.Seat != cfg.Seat {
			continue
		}
		if protected[r.MessageID] {
			continue
		}
		candidates = append(candidates, r)
		candidatesByID[r.MessageID] = r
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
	var selected []pruneEvidenceFile
	for _, f := range all {
		if f.id == newID || !removeIDs[f.id] || approved != nil && !approved[f.path] {
			continue
		}
		f.words = candidatesByID[f.id].Words
		selected = append(selected, f)
	}
	if !dryRun && len(selected) > 0 {
		// One owner record, including every physical copy, is one bounded
		// transaction. Public cleanup reacquires the lock for the next record.
		id := selected[0].id
		selected = slices.DeleteFunc(selected, func(f pruneEvidenceFile) bool { return f.id != id })
	}
	return pruneEvidenceCopies(root, selected, dryRun)
}
